package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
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
type streamWriter struct{ http.ResponseWriter }

func (w streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w streamWriter) arm() {
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(15 * time.Second))
}
func (w streamWriter) clear() {
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Time{})
}
func (w streamWriter) WriteHeader(code int) {
	w.arm()
	defer w.clear()
	w.ResponseWriter.WriteHeader(code)
}
func (w streamWriter) Write(data []byte) (int, error) {
	w.arm()
	defer w.clear()
	return w.ResponseWriter.Write(data)
}
func (w streamWriter) FlushError() error {
	w.arm()
	defer w.clear()
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w streamWriter) Flush() { _ = w.FlushError() }

func matchesHTTPHost(r *http.Request, listen netip.AddrPort) bool {
	host, err := netip.ParseAddrPort(r.Host)
	if err != nil || host.Port() != listen.Port() {
		return false
	}
	want := listen.Addr().Unmap()
	if want.IsUnspecified() {
		// 通配监听时只接受这条 TCP 连接实际到达的本机地址，不信任代理转发头。
		local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		if !ok {
			return false
		}
		want = local.AddrPort().Addr().Unmap()
	}
	return host.Addr().Unmap() == want
}

func protected(h *config.HTTP, next http.Handler) http.Handler {
	slots := make(chan struct{}, maxHTTPRequests)
	listen, _ := netip.ParseAddrPort(h.Address)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !matchesHTTPHost(r, listen) || r.URL.Path != h.Path || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		if os := r.Header.Values("Origin"); len(os) > 1 || len(os) == 1 && !slices.Contains(h.Origins, os[0]) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Server busy. Try again later.", http.StatusTooManyRequests)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxHTTPBody)
		// Older SDK protocols detach cancellation. In stateless mode this POST owns the call.
		r = r.WithContext(context.WithValue(r.Context(), httpRequestKey{}, r.Context()))
		stream := streamWriter{w}
		defer stream.arm() // Cover the final net/http flush after the handler returns.
		next.ServeHTTP(stream, r)
	})
}

func httpHandler(s *mcp.Server, h *config.HTTP) http.Handler {
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		MaxRequestBodyBytes:          maxHTTPBody,
		PropagateRequestCancellation: true,
	})
	return protected(h, handler)
}

func logHTTPStartup(w io.Writer, addr *net.TCPAddr) {
	fmt.Fprintf(w, "mysql-mcp: HTTP listening on %s\n", addr)
	if !addr.IP.IsLoopback() {
		fmt.Fprintln(w, "mysql-mcp: WARNING: Non-loopback HTTP may expose this service to other hosts. Bearer tokens, SQL and results travel in plaintext. Restrict network access and use TLS or an encrypted tunnel.")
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
