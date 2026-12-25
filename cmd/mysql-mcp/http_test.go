package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(d time.Time) error {
	r.deadlines = append(r.deadlines, d)
	return nil
}
func TestStreamDeadline(t *testing.T) {
	r := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := streamWriter{ResponseWriter: r}
	w.WriteHeader(200)
	w.Write([]byte("event"))
	w.Flush()
	if len(r.deadlines) != 6 || !r.Flushed {
		t.Fatal("stream deadline not refreshed")
	}
	for i := 0; i < len(r.deadlines); i += 2 {
		if !r.deadlines[i].After(time.Now()) || !r.deadlines[i+1].IsZero() {
			t.Fatal("write deadline must only cover active output")
		}
	}
}

func TestHTTPListen(t *testing.T) {
	var log strings.Builder
	listener, err := listenHTTP("127.0.0.1:0", &log)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	if !strings.Contains(log.String(), address) || strings.Contains(log.String(), "WARNING") {
		t.Fatal(log.String())
	}
	log.Reset()
	if other, err := listenHTTP(address, &log); err == nil {
		other.Close()
		t.Fatal("duplicate bind succeeded")
	}
	if log.Len() != 0 {
		t.Fatal("failed bind reported success")
	}
}

func TestHTTPStartupWarning(t *testing.T) {
	for _, ip := range []string{"127.0.0.2", "::1", "192.168.0.1", "203.0.113.1", "2001:db8::1", "0.0.0.0", "::"} {
		addr := &net.TCPAddr{IP: net.ParseIP(ip), Port: 8080}
		var log strings.Builder
		logHTTPStartup(&log, addr)
		wantWarning := ip != "127.0.0.2" && ip != "::1"
		if !strings.Contains(log.String(), addr.String()) || strings.Contains(log.String(), "WARNING") != wantWarning ||
			wantWarning && !strings.Contains(log.String(), "plaintext") {
			t.Errorf("unexpected startup log for %s: %s", ip, log.String())
		}
	}
}

func TestHTTPForwardedHost(t *testing.T) {
	// 通过真实回环连接发送 Docker 或反向代理保留的 Host，覆盖 SDK 自身的处理。
	ts := httptest.NewUnstartedServer(nil)
	h := &config.HTTP{Address: ts.Listener.Addr().String(), Path: "/mcp", Token: "placeholder"}
	ts.Config.Handler = httpHandler(newServer(&databaseRuntime{}), h)
	ts.Start()
	defer ts.Close()
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	for _, host := range []string{"host.docker.internal:13256", "proxy.example", "proxy.example:443", "[::1]:8080"} {
		req := toolPost(t.Context(), ts.URL+h.Path, body)
		req.Host = host
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(data), "sql_execute") {
			t.Errorf("Host %s: tools/list returned %d, error %v", host, resp.StatusCode, err)
		}
	}
}

func TestHTTPAccessLog(t *testing.T) {
	h := &config.HTTP{Address: "0.0.0.0:13256", Path: "/mcp", Token: "private-token"}
	var output strings.Builder
	handler := protected(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		io.WriteString(w, "private-result")
	}), &output)
	for _, tc := range []struct {
		path, token, origin, reason string
		status                      int
	}{
		{"/mcp", h.Token, "", "mcp", 200},
		{"/mcp", "private-invalid", "", "auth", 401},
		{"/mcp", h.Token, "https://private-origin.example", "origin", 403},
		{"/private-path", h.Token, "", "path", 404},
		{"/mcp?token=private-query", h.Token, "", "query", 404},
	} {
		output.Reset()
		req := httptest.NewRequest("POST", "http://host.docker.internal:13256"+tc.path, strings.NewReader("private-sql"))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("X-Forwarded-For", "private-forwarded")
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		line := output.String()
		if w.Code != tc.status || strings.Count(line, "\n") != 1 || strings.Contains(line, "private-") {
			t.Fatalf("unexpected response or log disclosure for %s", tc.reason)
		}
		for _, field := range []string{req.RemoteAddr, `method="POST"`, "status=" + strconv.Itoa(tc.status), "duration=", "reason=" + tc.reason} {
			if !strings.Contains(line, field) {
				t.Errorf("%s: missing %s", tc.reason, field)
			}
		}
	}
}

func TestHTTPBoundary(t *testing.T) {
	h := &config.HTTP{Address: "127.0.0.1:8080", Path: "/mcp", Token: "placeholder"}
	var output strings.Builder
	handler := protected(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }), &output)
	for _, tc := range []struct {
		host, token, origin string
		code                int
	}{
		{h.Address, "", "", 401}, {h.Address, "Bearer placeholder", "https://invalid.example", 403},
		{"host.docker.internal:13256", "", "", 401},
		{"host.docker.internal:13256", "Bearer placeholder", "https://invalid.example", 403},
		{"host.docker.internal:13256", "Bearer placeholder", "", 204}, {h.Address, "Bearer placeholder", "", 204},
	} {
		output.Reset()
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
		if strings.Contains(output.String(), "reason=host") || tc.code == 204 && !strings.Contains(output.String(), "reason=mcp") {
			t.Error("unexpected access log reason for", tc.host)
		}
	}
}

func toolPost(ctx context.Context, url, body string) *http.Request {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer placeholder")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	return req
}

func TestToolAnnotations(t *testing.T) {
	// Inspect the wire JSON because decoding into SDK booleans can hide missing fields.
	for _, path := range []string{"", "profiles.yaml"} {
		s := newServer(&databaseRuntime{spec: config.Config{YAMLPath: path}})
		handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
			&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
		req := toolPost(t.Context(), "http://127.0.0.1/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var response struct {
			Result struct {
				Tools []struct {
					Name        string
					Annotations map[string]any
					InputSchema struct {
						Required   []string
						Properties map[string]struct{ Description string }
					}
				}
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK {
			t.Fatalf("tools/list status %d: %v", w.Code, err)
		}
		want := map[string]bool{"list_database_profiles": true, "sql_execute": false}
		if path != "" {
			want["reload_database"] = false
		}
		for _, tool := range response.Result.Tools {
			readOnly, ok := want[tool.Name]
			if !ok {
				t.Fatalf("unexpected tool %q", tool.Name)
			}
			delete(want, tool.Name)
			if tool.Name == "sql_execute" {
				schema := tool.InputSchema
				if slices.Contains(schema.Required, "params") ||
					!strings.Contains(schema.Properties["sql"].Description, "Literal values") ||
					!strings.Contains(schema.Properties["params"].Description, "Omit when SQL has no placeholders") {
					t.Error("sql_execute schema must allow literal SQL without params")
				}
			}
			for key, value := range map[string]bool{
				"readOnlyHint": readOnly, "destructiveHint": !readOnly,
				"idempotentHint": readOnly, "openWorldHint": false,
			} {
				if got := tool.Annotations[key]; got != value {
					t.Errorf("%s.%s = %v, want %v", tool.Name, key, got, value)
				}
			}
		}
		if len(want) != 0 {
			t.Errorf("missing tools: %v", want)
		}
	}
}

func TestHTTPBodyLimit(t *testing.T) {
	h := &config.HTTP{Address: "127.0.0.1:8080", Path: "/mcp", Token: "placeholder"}
	handler := httpHandler(newServer(&databaseRuntime{}), h)
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	for _, tc := range []struct{ size, status int }{{maxHTTPBody, 200}, {maxHTTPBody + 1, 413}} {
		req := toolPost(t.Context(), "http://"+h.Address+h.Path, body+strings.Repeat(" ", tc.size-len(body)))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.status || w.Code == 200 && !strings.Contains(w.Body.String(), "sql_execute") {
			t.Fatalf("body %d, status %d", tc.size, w.Code)
		}
	}
}

func TestHTTPDisconnect(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	s := newServer(&databaseRuntime{})
	mcp.AddTool(s, &mcp.Tool{Name: "block"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(stopped)
		case <-time.After(5 * time.Second):
		}
		return toolFailure(context.Canceled), nil, nil
	})
	ts := httptest.NewUnstartedServer(nil)
	ts.Config.Handler = httpHandler(s, &config.HTTP{Address: ts.Listener.Addr().String(), Path: "/mcp", Token: "placeholder"})
	ts.Start()
	defer ts.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := toolPost(ctx, ts.URL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"block","arguments":{}}}`)
	go func() {
		if resp, err := ts.Client().Do(req); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not observe HTTP disconnect")
	}
}

func TestProfileAccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	spec := config.Config{Profiles: map[string]config.Profile{
		"prod": {Policy: config.Policy{Database: "a", Databases: []string{"a", "b"}, Allow: config.Permissions{Select: true}}},
		"dev":  {Policy: config.Policy{Database: "c", Databases: []string{"c"}, Allow: config.Permissions{Insert: true}}},
	}}
	server := newServer(&databaseRuntime{spec: spec, revision: 1})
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
	data := callMCP(t, cs, "list_database_profiles", map[string]any{}, false)
	var profiles profileList
	if json.Unmarshal([]byte(data), &profiles) != nil || len(profiles.Profiles) != 2 || profiles.Profiles[0].Permissions[0] != "INSERT" || profiles.Profiles[1].Databases[1] != "b" || profiles.ReloadSupported {
		t.Fatal(data)
	}
	if msg := callMCP(t, cs, "sql_execute", map[string]any{"profile": "hidden", "sql": "SELECT 1"}, true); !strings.Contains(msg, "PERMISSION_DENIED") {
		t.Error(msg)
	}
}

func callMCP(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, fail bool) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || len(out.Content) == 0 {
		t.Fatal(name, err)
	}
	msg := out.Content[0].(*mcp.TextContent).Text
	if out.IsError != fail {
		t.Fatalf("%s unexpected result: %s", name, msg)
	}
	return msg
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
		if err != nil || len(result.Tools) != 2 || result.Tools[0].Name != "list_database_profiles" || result.Tools[1].Name != "sql_execute" {
			t.Fatal("tool discovery", err)
		}
		for _, hint := range []string{"literal values", "Omit params", "Bind untrusted", "untrusted data"} {
			if !strings.Contains(result.Tools[1].Description, hint) {
				t.Fatalf("missing sql_execute guidance %q", hint)
			}
		}
		for _, tc := range []struct {
			name string
			args map[string]any
		}{
			{"sql_execute", map[string]any{"profile": "dev", "sql": "SELECT ?", "params": "private-marker"}},
			{"sql_execute", map[string]any{"profile": "dev", "sql": "SELECT ?", "params": []any{map[string]any{"key": "private-marker"}}}},
			{"sql_execute", map[string]any{"profile": "dev", "sql": "SELECT 1", "revision": "private-marker"}},
			{"sql_execute", map[string]any{"profile": "private-marker"}},
			{"list_database_profiles", map[string]any{"private-marker": true}},
		} {
			out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
			if err != nil || !out.IsError || len(out.Content) != 1 {
				t.Fatal("expected a tool input error", err)
			}
			raw, err := json.Marshal(out)
			if err != nil || strings.Contains(string(raw), "private-marker") {
				t.Fatal("invalid tool input echoed")
			}
			var d diagnostic
			if json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &d) != nil || d.Code != "INVALID_PARAMS" || d.Layer != "REQUEST" || out.StructuredContent == nil {
				t.Fatal("missing structured input diagnostic")
			}
		}
		if got := callMCP(t, session, "sql_execute", map[string]any{"profile": "missing", "sql": "SELECT 1"}, true); !strings.Contains(got, "PERMISSION_DENIED") {
			t.Fatal("policy diagnostic replaced")
		}
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStdioChild$")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.Env = []string{"MCP_TEST_CHILD=1", "MCP_MYSQL_PROFILES=dev", "MCP_MYSQL_DEV_HOST=db.invalid", "MCP_MYSQL_DEV_USER=reader", "MCP_MYSQL_DEV_DATABASE=orders,users", "MCP_MYSQL_DEV_PASSWORD=placeholder"}
	check(&mcp.CommandTransport{Command: cmd})
	if strings.Contains(stderr.String(), "mysql-mcp: HTTP") {
		t.Fatal("HTTP logs in stdio mode")
	}
	server := newServer(&databaseRuntime{revision: 1, spec: config.Config{Profiles: map[string]config.Profile{"dev": {Policy: config.Policy{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{Select: true}}}}}})
	ts := httptest.NewUnstartedServer(nil)
	ts.Config.Handler = httpHandler(server, &config.HTTP{Address: ts.Listener.Addr().String(), Path: "/mcp", Token: "placeholder"})
	ts.Start()
	defer ts.Close()
	check(&mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{}}})
}

func TestHTTPBackpressure(t *testing.T) {
	h := &config.HTTP{Address: "127.0.0.1:8080", Path: "/mcp", Token: "placeholder"}
	req := httptest.NewRequest("POST", "http://"+h.Address+h.Path, nil)
	req.Header.Set("Authorization", "Bearer placeholder")
	var handler http.Handler
	var output strings.Builder
	depth := 0
	handler = protected(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		depth++
		if depth > maxHTTPRequests {
			t.Fatal("limit ignored")
		}
		handler.ServeHTTP(w, req.Clone(t.Context()))
	}), &output)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if depth != maxHTTPRequests || w.Code != http.StatusTooManyRequests || !strings.Contains(output.String(), "status=429") {
		t.Fatal(depth, w.Code)
	}
}
