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

func protected(h *config.HTTP, next http.Handler) http.Handler {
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
		r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
		next.ServeHTTP(w, r)
	})
}

func httpHandler(s *mcp.Server, h *config.HTTP) http.Handler {
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true})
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
