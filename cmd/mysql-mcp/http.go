package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxHTTPRequests = 32
	maxHTTPBody     = 10 << 20
)

type httpRequestKey struct{}

// Limit each write separately so SQL and streaming waits do not consume the write budget.
type streamWriter struct {
	http.ResponseWriter
	status int
}

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *streamWriter) arm() {
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(15 * time.Second))
}
func (w *streamWriter) clear() {
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Time{})
}

// 首次写入或刷新会隐式发送 200。临时响应不能覆盖最终状态。
func (w *streamWriter) beginWrite(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.arm()
}
func (w *streamWriter) WriteHeader(code int) {
	w.beginWrite(code)
	defer w.clear()
	w.ResponseWriter.WriteHeader(code)
}
func (w *streamWriter) Write(data []byte) (int, error) {
	w.beginWrite(http.StatusOK)
	defer w.clear()
	return w.ResponseWriter.Write(data)
}
func (w *streamWriter) FlushError() error {
	w.beginWrite(http.StatusOK)
	defer w.clear()
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *streamWriter) Flush() { _ = w.FlushError() }

func protected(h *config.HTTP, next http.Handler, output io.Writer) http.Handler {
	slots := make(chan struct{}, maxHTTPRequests)
	access := log.New(output, "", log.LstdFlags)
	return http.HandlerFunc(func(raw http.ResponseWriter, r *http.Request) {
		start := time.Now()
		w := &streamWriter{ResponseWriter: raw}
		path, reason := h.Path, "mcp"
		defer func() {
			if r.Context().Err() != nil {
				reason = "canceled"
			} else if w.status == 0 {
				reason = "aborted"
			}
			access.Printf("mysql-mcp: HTTP remote=%q method=%.16q path=%q status=%d duration=%s reason=%s",
				r.RemoteAddr, r.Method, path, w.status, time.Since(start), reason)
		}()
		defer w.arm() // 在处理器返回后为 net/http 的最终刷新设置时限。
		// 未匹配的路径和查询串可能含有凭据，只记录拒绝原因。
		if r.URL.Path != h.Path {
			path, reason = "<unmatched>", "path"
			http.NotFound(w, r)
			return
		}
		if r.URL.RawQuery != "" {
			reason = "query"
			http.NotFound(w, r)
			return
		}
		if os := r.Header.Values("Origin"); len(os) > 1 || len(os) == 1 && !slices.Contains(h.Origins, os[0]) {
			reason = "origin"
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.Token)) != 1 {
			reason = "auth"
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			reason = "busy"
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Server busy. Try again later.", http.StatusTooManyRequests)
			return
		}
		r.Body = http.MaxBytesReader(raw, r.Body, maxHTTPBody)
		// Older SDK protocols detach cancellation. In stateless mode this POST owns the call.
		r = r.WithContext(context.WithValue(r.Context(), httpRequestKey{}, r.Context()))
		next.ServeHTTP(w, r)
		if w.status == 0 && r.Context().Err() == nil {
			w.status = http.StatusOK
		}
	})
}

func httpHandler(s *mcp.Server, h *config.HTTP) http.Handler {
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		MaxRequestBodyBytes:          maxHTTPBody,
		PropagateRequestCancellation: true,
		// Docker 和代理可经回环转发并保留外部 Host。外层仍校验 Origin 和令牌。
		DisableLocalhostProtection: true,
	})
	return protected(h, handler, os.Stderr)
}

func logHTTPStartup(w io.Writer, addr *net.TCPAddr) {
	fmt.Fprintf(w, "mysql-mcp: HTTP listening on %s\n", addr)
	if !addr.IP.IsLoopback() {
		fmt.Fprintln(w, "mysql-mcp: WARNING: Non-loopback HTTP accepts any Host header and may expose this service to other hosts. Bearer tokens, SQL and results travel in plaintext. Restrict network access and use TLS or an encrypted tunnel.")
	}
}

func listenHTTP(address string, w io.Writer) (*net.TCPListener, error) {
	addr, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	// 显式选择地址族，避免 0.0.0.0 在双栈主机上同时开放 IPv6。
	network := "tcp6"
	if addr.Addr().Unmap().Is4() {
		network = "tcp4"
	}
	listener, err := net.ListenTCP(network, net.TCPAddrFromAddrPort(addr))
	if err != nil {
		return nil, err
	}
	logHTTPStartup(w, listener.Addr().(*net.TCPAddr))
	return listener, nil
}

func serveHTTP(ctx context.Context, s *mcp.Server, h *config.HTTP) error {
	listener, err := listenHTTP(h.Address, os.Stderr)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: h.Address, Handler: httpHandler(s, h), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(stop); err != nil {
			return errors.Join(err, srv.Close())
		}
		return nil
	}
}
