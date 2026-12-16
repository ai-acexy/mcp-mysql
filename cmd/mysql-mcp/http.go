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
