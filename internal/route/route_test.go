package route

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

func TestConnectRetainsBufferedGreeting(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "CONNECT" || req.Host != "db.test:3306" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c, b, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		fmt.Fprint(b, "HTTP/1.1 200 Connection Established\r\n\r\nmysql greeting")
		b.Flush()
	}))
	defer proxy.Close()
	open := httpConnect(&net.Dialer{}, config.Proxy{Type: "http-connect", Address: strings.TrimPrefix(proxy.URL, "http://")}, "")
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	c, err := open(ctx, "tcp", "db.test:3306")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, len("mysql greeting"))
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "mysql greeting" {
		t.Fatalf("read greeting %q: %v", b, err)
	}
}

func TestConnectFailureIsReported(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	open := httpConnect(&net.Dialer{}, config.Proxy{Type: "http-connect", Address: strings.TrimPrefix(proxy.URL, "http://")}, "")
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	c, err := open(ctx, "tcp", "db.test:3306")
	if c != nil {
		c.Close()
		t.Fatal("unexpected connection")
	}
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("unexpected error %v", err)
	}
}
