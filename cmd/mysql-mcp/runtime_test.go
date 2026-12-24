package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	const base = "databases:\n  stable: {host: 127.0.0.1, port: 1, database: orders, user: u, password: placeholder}\n"
	const dev = "  dev: {host: 127.0.0.1, port: 1, database: dev, user: u, password: placeholder}\n"
	write(base + dev + "  old: {host: 127.0.0.1, port: 1, database: old, user: u, password: placeholder}\n")
	spec, err := config.LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := newRuntime(spec)
	initial := rt.revision
	defer rt.close()
	stable, prior := rt.pools["stable"], rt.pools["dev"]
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
	for _, tc := range []struct {
		args map[string]any
		code string
	}{
		{map[string]any{"revision": initial}, "INVALID_PARAMS"},
		{map[string]any{"profile": "dev"}, "INVALID_PARAMS"},
		{map[string]any{"profile": nil}, "INVALID_PARAMS"},
		{map[string]any{"profile": nil, "revision": nil}, "INVALID_PARAMS"},
		{map[string]any{"profile": "", "revision": initial}, "INVALID_PARAMS"},
		{map[string]any{"profile": "dev", "revision": initial + 1}, "CONFIGURATION_CHANGED"},
		{map[string]any{"profile": "missing", "revision": initial}, "PERMISSION_DENIED"},
	} {
		msg := callMCP(t, cs, "reload_database", tc.args, true)
		if !strings.Contains(msg, tc.code) || rt.revision != initial {
			t.Fatal("invalid reconnect changed configuration", msg)
		}
	}
	rt.reloadMu.Lock()
	_, busy := rt.reload(t.Context(), reloadInput{})
	rt.reloadMu.Unlock()
	if busy == nil || !strings.Contains(busy.Error(), "RELOAD_BUSY") {
		t.Error("parallel reload accepted")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := rt.reload(cancelled, reloadInput{}); !errors.Is(err, context.Canceled) || rt.revision != initial {
		t.Fatal("cancelled reload changed state")
	}
	for _, bad := range []string{"databases: [placeholder", "transport: http\nhttp: {token: placeholder, profiles: [stable]}\n" + base, base + "  invalid: {host: 127.0.0.1, port: 1, database: a, user: u, password: placeholder, permissions: [unknown]}"} {
		write(bad)
		msg := callMCP(t, cs, "reload_database", map[string]any{}, true)
		if !strings.Contains(msg, "Previous configuration remains active") || strings.Contains(msg, "placeholder") || strings.Contains(msg, path) || rt.revision != initial || rt.pools["dev"] != prior {
			t.Fatal("reload rollback", msg)
		}
	}
	write(base + "  dev:\n    host: db.invalid\n    user: u\n    password: placeholder\n    database: [a, b]\n    tablePermissions:\n      - {permissions: [select], tables: {a: [x]}}\n      - {permissions: [typo], tables: {a: [x]}}\n      - {permissions: [], tables: [y]}\n")
	badReload, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "reload_database", Arguments: map[string]any{}})
	if err != nil || !badReload.IsError || badReload.StructuredContent == nil || rt.revision != initial || rt.pools["dev"] != prior {
		t.Fatal("invalid permission reload did not roll back")
	}
	var details diagnostic
	report := badReload.Content[0].(*mcp.TextContent).Text
	if json.Unmarshal([]byte(report), &details) != nil || details.Code != "RELOAD_FAILED" || len(details.Issues) != 3 || details.Issues[0].Path != "databases.dev.tablePermissions[1].permissions[0]" || details.Issues[1].RelatedLine != 9 || details.Issues[2].Code != "TABLE_DATABASE_REQUIRED" || strings.Contains(report, "placeholder") || strings.Contains(report, "typo") {
		t.Fatal("incorrect config diagnostic", report)
	}
	write(base + strings.Replace(dev, "placeholder", "rotated", 1) + "  fresh: {host: 127.0.0.1, port: 1, database: fresh, user: u, password: placeholder, permissions: [], tablePermissions: [{permissions: [select], tables: [orders]}, {permissions: [], tables: [hidden]}]}\n")
	changed := rt.active.Done()
	msg := callMCP(t, cs, "reload_database", map[string]any{}, false)
	select {
	case <-changed:
	default:
		t.Fatal("old requests did not observe the revision switch")
	}
	var result reloadResult
	if json.Unmarshal([]byte(msg), &result) != nil || result.Revision != initial+1 || result.ConnectionVerified ||
		!strings.Contains(result.NextAction, "sql_execute") || !result.ReloadSupported || len(result.Profiles) != 3 {
		t.Fatal("invalid reload snapshot or instructions")
	}
	if !strings.Contains(msg, "tablePermissions") || !strings.Contains(msg, "\"permissions\":[]") {
		t.Fatal("missing grouped permissions")
	}
	if strings.Contains(msg, "rotated") || strings.Contains(msg, "127.0.0.1") {
		t.Fatal("reload leaked connection details")
	}
	if strings.Join(result.Updated, ",") != "dev" || strings.Join(result.Added, ",") != "fresh" ||
		strings.Join(result.Removed, ",") != "old" || strings.Join(result.Unchanged, ",") != "stable" {
		t.Fatal(msg)
	}
	checkTools()
	if rt.pools["stable"] != stable || rt.pools["dev"] == prior {
		t.Error("pool reuse")
	}
	msg = callMCP(t, cs, "list_database_profiles", map[string]any{}, false)
	var listed profileList
	if json.Unmarshal([]byte(msg), &listed) != nil || !reflect.DeepEqual(result.profileList, listed) {
		t.Fatal("reload and list returned different profile snapshots")
	}
	if !strings.Contains(msg, "fresh") || strings.Contains(msg, "old") || strings.Contains(msg, "rotated") || strings.Contains(msg, "127.0.0.1") {
		t.Error(msg)
	}
	out, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "sql_execute", Arguments: map[string]any{"profile": "stable", "sql": "SELECT 1"}})
	if err != nil || !out.IsError || out.StructuredContent == nil || len(out.Content) != 1 {
		t.Fatal("missing structured SQL error", err)
	}
	var issue diagnostic
	text := out.Content[0].(*mcp.TextContent).Text
	if json.Unmarshal([]byte(text), &issue) != nil || issue.Code != "MYSQL_CONNECTION_FAILED" || issue.Layer != "MYSQL" || strings.Contains(text, "127.0.0.1") {
		t.Fatal("incorrect SQL diagnostic", text)
	}
	for _, item := range listed.Profiles {
		if item.Failure == nil || item.Failure.Code != issue.Code || item.Failure.Layer != issue.Layer {
			t.Fatal("inconsistent list/reload/execute diagnostics")
		}
	}
	for name, want := range map[string]string{"old": "PERMISSION_DENIED", "dev": "CONFIGURATION_CHANGED"} {
		msg = callMCP(t, cs, "sql_execute", map[string]any{"profile": name, "sql": "SELECT 1", "revision": initial}, true)
		if !strings.Contains(msg, want) {
			t.Error(msg)
		}
	}
}

func TestTargetedReconnect(t *testing.T) {
	p := config.Profile{ConnectTimeout: time.Second, MaxOpen: 2}
	spec := config.Config{YAMLPath: filepath.Join(t.TempDir(), "missing.yaml"), Profiles: map[string]config.Profile{"dev": p, "other": p}}
	dev, other := &idleTestConnector{}, &idleTestConnector{}
	old := openProfilePool(sessionConnector{Connector: dev}, p.MaxOpen)
	untouched := openProfilePool(sessionConnector{Connector: other}, p.MaxOpen)
	rt := &databaseRuntime{spec: spec, pools: map[string]*profilePool{"dev": old, "other": untouched}, revision: 17}
	defer rt.close()
	inUse := borrow(t, old.DB)
	defer inUse.Close()
	name, revision := "dev", 17
	input := reloadInput{Profile: &name, Revision: &revision}
	out, err := rt.reload(t.Context(), input)
	if err != nil || out.Reconnected != name || out.Revision != revision || !out.Profiles[0].Available || out.Profiles[1].Status != "unknown" || out.ConnectionVerified {
		t.Fatal("unexpected reconnect result", out, err)
	}
	if rt.pools["dev"] == old || len(dev.sessions) != 2 || len(other.sessions) != 0 || rt.pools["other"] != untouched || inUse.PingContext(t.Context()) != nil {
		t.Fatal("reconnect affected another target or interrupted active SQL")
	}
	fresh := rt.pools[name]
	fresh.connector.Connector = &retryConnector{stage: "connect", failure: errors.New("private failure")}
	if _, err := rt.reload(t.Context(), input); err == nil || rt.pools[name] != fresh || rt.revision != revision || strings.Contains(err.Error(), "private") {
		t.Fatal("failed reconnect replaced active pool or leaked details")
	}
}

func TestReloadHTTPScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "http.yaml")
	write := func(visible, access string) {
		t.Helper()
		data := "transport: http\nhttp: {token: placeholder, profiles: [" + visible + "]}\ndatabases:\n  dev: {host: 127.0.0.1, port: 1, user: u, password: placeholder, database: d, permissions: [" + access + "]}\n  prod: {host: 127.0.0.1, port: 1, user: u, password: placeholder, database: p}\n"
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("dev", "select")
	spec, err := config.LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := newRuntime(spec)
	initial := rt.revision
	defer rt.close()
	prod := "prod"
	if _, err := rt.reload(t.Context(), reloadInput{Profile: &prod, Revision: &initial}); err == nil || toolDiagnostic(err).Code != "PERMISSION_DENIED" {
		t.Fatal("hidden profile accepted for reconnect")
	}
	hidden := "transport: http\nhttp: {token: placeholder, profiles: [dev]}\ndatabases:\n  dev: {host: db.invalid, user: u, password: placeholder, database: d}\n  prod: {host: db.invalid, user: u, password: placeholder, database: internal, tablePermissions: [{permissions: [bad], tables: [x]}]}\n"
	if err := os.WriteFile(path, []byte(hidden), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = rt.reload(t.Context(), reloadInput{})
	if err == nil {
		t.Fatal("invalid hidden configuration accepted")
	}
	issues := toolDiagnostic(err).Issues
	if len(issues) != 1 || issues[0].Path != "$" || issues[0].Line != 0 || issues[0].Profile != "" {
		t.Fatal("hidden profile exposed")
	}
	write("dev, prod", "select")
	if _, err := rt.reload(t.Context(), reloadInput{}); err == nil || !strings.Contains(err.Error(), "RESTART_REQUIRED") {
		t.Fatal("HTTP scope expansion accepted")
	}
	write("dev", "insert")
	list, err := rt.reload(t.Context(), reloadInput{})
	if err != nil {
		t.Fatal(err)
	}
	if list.Revision != initial+1 || len(list.Profiles) != 1 || list.Profiles[0].Name != "dev" || strings.Join(list.Profiles[0].Permissions, ",") != "INSERT" {
		t.Fatal("wrong HTTP scope")
	}
}

// Simulate success, failure and timeouts with an in-memory driver.
type probeDriver struct {
	ping func(context.Context) error
}

func (d probeDriver) Connect(context.Context) (driver.Conn, error) {
	return probeConn{ping: d.ping}, nil
}
func (d probeDriver) Driver() driver.Driver { return nil }

type probeConn struct {
	driver.Conn
	ping func(context.Context) error
}

func (c probeConn) Ping(ctx context.Context) error { return c.ping(ctx) }
func (c probeConn) Close() error                   { return nil }

func TestIsolatedProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.yaml")
	const valid = "  good: {host: 127.0.0.1, port: 1, database: d, user: u, password: placeholder}\n"
	bad := "  bad: {host: 127.0.0.1, port: 1, database: d, user: u, password: placeholder, tls: {caFile: " + filepath.ToSlash(path) + ".missing}}\n"
	write := func(profiles string) {
		if err := os.WriteFile(path, []byte("databases:\n"+profiles), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(valid + bad)
	spec, err := config.LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := newRuntime(spec)
	initial := rt.revision
	defer rt.close()
	if rt.pools["bad"] != nil || rt.pools["good"] == nil {
		t.Fatal("failed pool affected healthy profile")
	}
	rt.pools["good"].Close()
	var calls atomic.Int32
	rt.pools["good"] = &profilePool{DB: sql.OpenDB(probeDriver{ping: func(context.Context) error { calls.Add(1); return nil }})}
	check := func(l profileList) {
		t.Helper()
		if len(l.Profiles) != 2 || l.Profiles[0].Available || !strings.Contains(l.Profiles[0].Failure.Error(), "TLS CA") || strings.Contains(l.Profiles[0].Failure.Error(), path) || !l.Profiles[1].Available || l.Profiles[1].Failure != nil {
			t.Fatal("incorrect availability")
		}
	}
	check(rt.list(t.Context()))
	if _, err := rt.execute(t.Context(), executeInput{Profile: "bad", SQL: "SELECT 1"}); err == nil || !strings.Contains(err.Error(), "MYSQL_TLS_FAILED") {
		t.Fatal(err)
	}
	result, err := rt.reload(t.Context(), reloadInput{})
	if err != nil || result.ConnectionVerified || len(result.Removed) != 0 || result.Revision != initial+1 {
		t.Fatal("partial reload failed", err)
	}
	check(result.profileList)
	check(rt.list(t.Context()))
	if calls.Load() != 2 {
		t.Fatal("reload must refresh and seed cache", calls.Load())
	}
	write(valid)
	result, err = rt.reload(t.Context(), reloadInput{})
	if err != nil || !result.ConnectionVerified || strings.Join(result.Removed, ",") != "bad" {
		t.Fatal("unavailable profile removal", err)
	}
	write(bad)
	result, err = rt.reload(t.Context(), reloadInput{})
	if err != nil || len(result.Profiles) != 1 || result.Profiles[0].Available || len(rt.pools) != 0 {
		t.Fatal("all unavailable configuration", err)
	}
}

func TestProbeFailures(t *testing.T) {
	spec := config.Config{Profiles: map[string]config.Profile{"failed": {}, "slow": {}, "works": {}}}
	pools := map[string]*profilePool{}
	for name, ping := range map[string]func(context.Context) error{
		"failed": func(context.Context) error { return errors.New("private connection details") },
		"slow":   func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
		"works":  func(context.Context) error { return nil },
	} {
		db := sql.OpenDB(probeDriver{ping: ping})
		defer db.Close()
		pools[name] = &profilePool{DB: db}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	rt := databaseRuntime{spec: spec, pools: pools, revision: 1}
	got := rt.list(ctx).Profiles
	if got[0].Available || got[0].Failure == nil || strings.Contains(got[0].Failure.Error(), "private") || got[1].Available || !strings.Contains(got[1].Failure.Error(), "deadline") || !got[2].Available {
		t.Error("ping isolation or redaction failed")
	}
}

type pendingSession struct {
	countingSession
	started chan struct{}
	finish  chan struct{}
}

func (s *pendingSession) QueryContext(ctx context.Context, sql string, args []driver.NamedValue) (driver.Rows, error) {
	if sql == "SELECT 1" {
		close(s.started)
		select {
		case <-s.finish:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.countingSession.QueryContext(ctx, sql, args)
}

func TestReloadDrainsOutsideLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.yaml")
	if err := os.WriteFile(path, []byte("databases:\n  new: {host: 127.0.0.1, port: 1, user: u, password: placeholder, database: d}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	session := &pendingSession{started: make(chan struct{}), finish: make(chan struct{})}
	old := &profilePool{DB: sql.OpenDB(sessionConnector{Connector: countingConnector{session: session}})}
	p := config.Profile{Policy: config.Policy{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true}}, QueryTimeout: 5 * time.Second, MaxBytes: 256, MaxRows: 1}
	rt := databaseRuntime{revision: 1, spec: config.Config{YAMLPath: path, Profiles: map[string]config.Profile{"old": p}}, pools: map[string]*profilePool{"old": old}}
	rt.active, rt.expire = context.WithCancel(t.Context())
	defer rt.close()
	query := make(chan error, 1)
	go func() {
		_, err := rt.execute(t.Context(), executeInput{Profile: "old", SQL: "SELECT 1"})
		query <- err
	}()
	select {
	case <-session.started:
	case err := <-query:
		t.Fatal("query did not start", err)
	case <-time.After(3 * time.Second):
		t.Fatal("query timed out before reload")
	}
	done := make(chan error, 1)
	go func() { _, err := rt.reload(t.Context(), reloadInput{}); done <- err }()
	select {
	case err := <-done:
		if err != nil || rt.revision != 2 {
			t.Fatal("reload", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reload waited for the old request")
	}
	rt.cleanup.Wait()
	if old.Ping() == nil {
		t.Fatal("retired pool still open")
	}
	close(session.finish)
	if err := <-query; err != nil || session.closed.Load() != 1 {
		t.Fatal("retirement interrupted the query or leaked its connection", err)
	}
}

func TestRevisionAndRetirementLimit(t *testing.T) {
	a, b := newRuntime(config.Config{}), newRuntime(config.Config{})
	defer a.close()
	defer b.close()
	if a.revision <= 0 || a.revision >= 1<<53 || a.revision == b.revision {
		t.Fatal("invalid process revisions")
	}
	a.retiring.Store(2)
	if _, err := a.reload(t.Context(), reloadInput{}); err == nil || toolDiagnostic(err).Code != "RELOAD_BUSY" {
		t.Fatal("unbounded retirement")
	}
}

type nameModeSession struct {
	countingSession
	mode int64
}

func (s *nameModeSession) QueryContext(ctx context.Context, text string, args []driver.NamedValue) (driver.Rows, error) {
	if text == "SELECT @@lower_case_table_names" {
		s.calls = append(s.calls, text)
		if s.fail {
			return nil, errors.New("private mode query failure")
		}
		return &oneRow{values: []driver.Value{s.mode}}, nil
	}
	rows, err := s.countingSession.QueryContext(ctx, text, args)
	if err == nil && strings.HasSuffix(text, ",@@lower_case_table_names") {
		row := rows.(*oneRow)
		row.values = append(row.values, s.mode)
	}
	return rows, err
}

func TestTableNameModeReload(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode int64
		fail bool
	}{
		{"exact", 0, false}, {"folded", 1, false}, {"preserved", 2, false}, {"mode unavailable", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db.yaml")
			const body = "databases:\n  dev:\n    host: db.invalid\n    user: u\n    password: placeholder\n    database: d\n    permissions: []\n    tablePermissions:\n      - {permissions: [select], tables: [Orders]}\n      - {permissions: [], tables: [orders]}\n"
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			spec, err := config.LoadYAML(path)
			if err != nil {
				t.Fatal(err)
			}
			rt := newRuntime(spec)
			defer rt.close()
			rt.pools["dev"].Close()
			s := &nameModeSession{mode: tc.mode}
			s.fail = tc.fail
			db := &profilePool{DB: sql.OpenDB(sessionConnector{Connector: countingConnector{session: s}})}
			rt.pools["dev"] = db
			initial := rt.revision
			rt.list(t.Context())
			if len(s.calls) != 0 {
				t.Fatal("list queried server mode")
			}
			out, err := rt.reload(t.Context(), reloadInput{})
			if len(s.calls) != 1 {
				t.Fatal("missing mode check")
			}
			if tc.fail {
				if err != nil || out.ConnectionVerified || out.Revision != initial+1 || out.Profiles[0].Available || strings.Contains(out.Profiles[0].Failure.Error(), "private") {
					t.Fatal("mode query failure must be reported as unavailable", err)
				}
				listed := rt.list(t.Context()).Profiles[0]
				if listed.Available || listed.Failure == nil || listed.Failure.Code != out.Profiles[0].Failure.Code || len(s.calls) != 1 {
					t.Fatal("a cached ping hid the failed mode check")
				}
				return
			}
			if tc.mode == 0 {
				if err != nil || !out.ConnectionVerified || out.Revision != initial+1 {
					t.Fatal("exact name reload", err)
				}
			} else {
				var d *diagnostic
				if !errors.As(err, &d) || d.Code != "RELOAD_FAILED" || len(d.Issues) != 1 || d.Issues[0].Code != "TABLE_NAME_CONFLICT" || d.Issues[0].Line != 10 || d.Issues[0].RelatedLine != 9 || rt.revision != initial || rt.pools["dev"] != db {
					t.Fatal("conflicting reload", err)
				}
			}
			// 冷启动没有候选探测，物理会话仍须独立防止错误规则生效。
			for _, name := range []string{"Orders", "orders"} {
				_, err := rt.execute(t.Context(), executeInput{Profile: "dev", SQL: "SELECT * FROM " + name})
				switch {
				case tc.mode != 0:
					if err == nil || !strings.Contains(err.Error(), "TABLE_NAME_CONFLICT") {
						t.Fatal("expected session conflict", err)
					}
				case name == "Orders":
					if err != nil {
						t.Fatal("expected allowed case", err)
					}
				default:
					if err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") {
						t.Fatal("expected denied case", err)
					}
				}
			}
		})
	}
}

func TestTableNameSessionReuse(t *testing.T) {
	for _, mode := range []int64{0, 1, 2} {
		s := &nameModeSession{mode: mode}
		db := &profilePool{DB: sql.OpenDB(sessionConnector{Connector: countingConnector{session: s}})}
		p := config.Profile{QueryTimeout: time.Second, MaxRows: 10, MaxBytes: 256,
			Policy: config.Policy{Database: "d", Databases: []string{"d"}, TablePermissions: config.TablePermissions{"d": {"Orders": {Select: true}}}}}
		rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"dev": p}}, pools: map[string]*profilePool{"dev": db}}
		_, invalid := rt.probeProfiles(t.Context(), true)
		if invalid != nil || len(s.calls) != 0 {
			t.Fatal("unexpected name probe")
		}
		for _, name := range []string{"Orders", "orders", "ORDERS", "items", "Orders"} {
			count := len(s.calls)
			stmt := executeInput{Profile: "dev", SQL: "SELECT * FROM " + name}
			_, err := rt.execute(t.Context(), stmt)
			if name == "items" || mode == 0 && name != "Orders" {
				if err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") || len(s.calls) != count {
					t.Fatalf("mode %d, denied %s: %v", mode, name, err)
				}
			} else if err != nil || s.calls[len(s.calls)-1] != stmt.SQL {
				t.Fatalf("mode %d, original query %s: %v", mode, name, err)
			}
		}
		rt.close()
		if strings.Count(strings.Join(s.calls, ";"), "@@lower_case_table_names") != 1 || p.FoldTableNames || p.PermissionsFor("d", "orders").Select {
			t.Fatal("physical connection should initialize once without changing the profile")
		}
	}
}
