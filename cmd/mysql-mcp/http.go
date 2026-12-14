package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"slices"
	"time"
)

const (
	maxHTTPRequests = 32
	maxHTTPBody     = 10 << 20
)

type httpRequestKey struct{}

// 只约束单次输出，避免等待 SQL 或流式消息时耗尽固定的总写入时限。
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

func protected(h *config.HTTP, next http.Handler) http.Handler {
	slots := make(chan struct{}, maxHTTPRequests)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != h.Address || r.URL.Path != h.Path || r.URL.RawQuery != "" {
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
		// 旧协议的 SDK 会剥离取消信号。无状态模式下工具调用只属于本次 POST。
		r = r.WithContext(context.WithValue(r.Context(), httpRequestKey{}, r.Context()))
		stream := streamWriter{w}
		defer stream.arm() // 覆盖 net/http 在处理函数返回后的最终刷新。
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
func serveHTTP(ctx context.Context, s *mcp.Server, h *config.HTTP) error {
	srv := &http.Server{Addr: h.Address, Handler: httpHandler(s, h), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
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
