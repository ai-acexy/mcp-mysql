package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReloadDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.yaml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const base = "databases:\n  stable: {host: db.invalid, database: orders, user: u, password: placeholder}\n"
	const dev = "  dev: {host: db.invalid, database: dev, user: u, password: placeholder}\n"
	write(base + dev + "  old: {host: db.invalid, database: old, user: u, password: placeholder}\n")
	spec, err := config.LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := newRuntime(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.close()
	stable, prior := rt.dbs["stable"], rt.dbs["dev"]
	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(rt).Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	checkTools := func() {
		l, err := cs.ListTools(t.Context(), nil)
		if err != nil || len(l.Tools) != 3 || l.Tools[0].Name != "list_database_profiles" || l.Tools[1].Name != "reload_database" || l.Tools[2].Name != "sql_execute" {
			t.Fatal("fixed tools", err)
		}
		schema, err := json.Marshal(l.Tools[1].OutputSchema)
		if err != nil || !strings.Contains(string(schema), `"profiles"`) || !strings.Contains(string(schema), `"revision"`) {
			t.Fatal("reload output schema must describe the profile snapshot")
		}
	}
	checkTools()
	rt.reloadMu.Lock()
	_, busy := rt.reload(t.Context())
	rt.reloadMu.Unlock()
	if busy == nil || !strings.Contains(busy.Error(), "RELOAD_BUSY") {
		t.Error("parallel reload accepted")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := rt.reload(cancelled); !errors.Is(err, context.Canceled) || rt.list().Revision != 1 {
		t.Fatal("cancelled reload changed state")
	}
	for _, bad := range []string{"databases: [placeholder", "transport: http\nhttp: {token: placeholder, profiles: [stable]}\n" + base, base + "  invalid: {host: db.invalid, database: a, user: u, password: placeholder, tls: {caFile: " + path + ".missing}}"} {
		write(bad)
		msg := callMCP(t, cs, "reload_database", map[string]any{}, true)
		if !strings.Contains(msg, "Previous configuration remains active") || strings.Contains(msg, "placeholder") || strings.Contains(msg, path) || rt.list().Revision != 1 || rt.dbs["dev"] != prior {
			t.Fatal("reload rollback", msg)
		}
	}
	write(base + strings.Replace(dev, "placeholder", "rotated", 1) + "  fresh: {host: db.invalid, database: fresh, user: u, password: placeholder}\n")
	msg := callMCP(t, cs, "reload_database", map[string]any{}, false)
	var result reloadResult
	if json.Unmarshal([]byte(msg), &result) != nil || result.Revision != 2 || result.ConnectionVerified ||
		!strings.Contains(result.NextAction, "sql_execute") || !result.ReloadSupported || len(result.Profiles) != 3 {
		t.Fatal("invalid reload snapshot or instructions")
	}
	if strings.Contains(msg, "rotated") || strings.Contains(msg, "db.invalid") {
		t.Fatal("reload leaked connection details")
	}
	if strings.Join(result.Updated, ",") != "dev" || strings.Join(result.Added, ",") != "fresh" ||
		strings.Join(result.Removed, ",") != "old" || strings.Join(result.Unchanged, ",") != "stable" {
		t.Fatal(msg)
	}
	checkTools()
	if rt.dbs["stable"] != stable || rt.dbs["dev"] == prior {
		t.Error("pool reuse")
	}
	msg = callMCP(t, cs, "list_database_profiles", map[string]any{}, false)
	var listed profileList
	if json.Unmarshal([]byte(msg), &listed) != nil || !reflect.DeepEqual(result.profileList, listed) {
		t.Fatal("reload and list returned different profile snapshots")
	}
	if !strings.Contains(msg, "fresh") || strings.Contains(msg, "old") || strings.Contains(msg, "rotated") || strings.Contains(msg, "db.invalid") {
		t.Error(msg)
	}
	for name, want := range map[string]string{"old": "PERMISSION_DENIED", "dev": "CONFIGURATION_CHANGED"} {
		msg = callMCP(t, cs, "sql_execute", map[string]any{"profile": name, "sql": "SELECT 1", "revision": 1}, true)
		if !strings.Contains(msg, want) {
			t.Error(msg)
		}
	}
}

func TestReloadHTTPScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "http.yaml")
	write := func(visible, access string) {
		t.Helper()
		data := "transport: http\nhttp: {token: placeholder, profiles: [" + visible + "]}\ndatabases:\n  dev: {host: db.invalid, user: u, password: placeholder, database: d, permissions: [" + access + "]}\n  prod: {host: db.invalid, user: u, password: placeholder, database: p}\n"
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("dev", "select")
	spec, err := config.LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := newRuntime(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.close()
	write("dev, prod", "select")
	if _, err := rt.reload(t.Context()); err == nil || !strings.Contains(err.Error(), "RESTART_REQUIRED") {
		t.Fatal("HTTP scope expansion accepted")
	}
	write("dev", "insert")
	list, err := rt.reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if list.Revision != 2 || len(list.Profiles) != 1 || list.Profiles[0].Name != "dev" || strings.Join(list.Profiles[0].Permissions, ",") != "INSERT" {
		t.Fatal("wrong HTTP scope")
	}
}
