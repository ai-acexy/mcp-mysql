package main

import (
	"context"
	"database/sql"
	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestHTTPBoundary(t *testing.T) {
	h := &config.HTTP{Address: "127.0.0.1:8080", Path: "/mcp", Token: "placeholder"}
	handler := protected(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, tc := range []struct {
		host, token, origin string
		code                int
	}{
		{h.Address, "", "", 401}, {h.Address, "Bearer placeholder", "https://invalid.example", 403},
		{"another.example", "Bearer placeholder", "", 404}, {h.Address, "Bearer placeholder", "", 204},
	} {
		req := httptest.NewRequest("POST", "http://"+tc.host+h.Path, nil)
		req.Header.Set("Authorization", tc.token)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Errorf("got %d want %d", w.Code, tc.code)
		}
	}
}

func TestTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	spec := config.Config{Environment: true, Profiles: map[string]config.Profile{
		"prod": {Database: "a", Databases: []string{"a", "b"}, Allow: config.Permissions{Select: true}},
		"dev":  {Database: "c", Databases: []string{"c"}, Allow: config.Permissions{Insert: true}},
	}}
	server := newServer(spec, map[string]*sql.DB{}, []string{"dev", "prod"})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	result, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 2 {
		t.Fatal(len(result.Tools))
	}
	for _, tool := range result.Tools {
		switch tool.Name {
		case "mysql_prod_execute":
			if !tool.Annotations.ReadOnlyHint || !strings.Contains(tool.Description, "a, b") {
				t.Error(tool.Description)
			}
		case "mysql_dev_execute":
			if tool.Annotations.ReadOnlyHint || !strings.Contains(tool.Description, "INSERT") {
				t.Error(tool.Description)
			}
		default:
			t.Error(tool.Name)
		}
	}
}

func TestStdioChild(t *testing.T) {
	if os.Getenv("MCP_TEST_CHILD") != "1" {
		return
	}
	main()
	os.Exit(0)
}

type bearer struct{}

func (bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer placeholder")
	return http.DefaultTransport.RoundTrip(r)
}

func TestTransports(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	check := func(transport mcp.Transport) {
		t.Helper()
		c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := c.Connect(ctx, transport, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		result, err := session.ListTools(ctx, nil)
		if err != nil || len(result.Tools) != 1 || result.Tools[0].Name != "mysql_dev_execute" {
			t.Fatal("tool discovery", err)
		}
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStdioChild$")
	cmd.Env = []string{"MCP_TEST_CHILD=1", "MCP_MYSQL_PROFILES=dev", "MCP_MYSQL_DEV_HOST=db.invalid", "MCP_MYSQL_DEV_USER=reader", "MCP_MYSQL_DEV_DATABASE=orders,users", "MCP_MYSQL_DEV_PASSWORD=placeholder"}
	check(&mcp.CommandTransport{Command: cmd})
	server := newServer(config.Config{Environment: true, Profiles: map[string]config.Profile{"dev": {Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{Select: true}}}}, nil, []string{"dev"})
	ts := httptest.NewUnstartedServer(nil)
	ts.Config.Handler = httpHandler(server, &config.HTTP{Address: ts.Listener.Addr().String(), Path: "/mcp", Token: "placeholder"})
	ts.Start()
	defer ts.Close()
	check(&mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{}}})
}
