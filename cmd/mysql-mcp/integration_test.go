//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/go-sql-driver/mysql"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type result struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated"`
}

// Create isolated databases and users only on the designated local test instance. Leave existing tables untouched.
func TestLocalMySQL(t *testing.T) {
	port := os.Getenv("MYSQL_TEST_PORT")
	user := os.Getenv("MYSQL_TEST_USER")
	password := os.Getenv("MYSQL_TEST_PASSWORD")
	if port == "" || user == "" || password == "" {
		t.Skip("local integration settings missing")
	}
	if port != "13306" {
		t.Fatal("integration tests require the disposable local instance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net, cfg.Addr = user, password, "tcp", net.JoinHostPort("127.0.0.1", port)
	cfg.Timeout = 4 * time.Second
	cfg.ReadTimeout = 6 * time.Second
	cfg.WriteTimeout = 6 * time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal("invalid test connector")
	}
	admin := sql.OpenDB(connector)
	t.Cleanup(func() { admin.Close() })
	var version string
	if err := admin.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
		t.Fatal(databaseError("connect", err))
	}
	t.Log("MySQL", version)
	if !strings.HasPrefix(version, "8.") {
		t.Fatal("unsupported MySQL version")
	}
	id := "mcp" + strings.ToLower(rand.Text()[:16])
	a, b := id+"a", id+"b"
	setup := func(action, stmt string) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, stmt); err != nil {
			t.Fatal(databaseError(action, err))
		}
	}
	cleanup := func(stmt string) {
		t.Cleanup(func() {
			c, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if _, err := admin.ExecContext(c, stmt); err != nil {
				t.Error("cleanup", stmt, databaseError("remove fixture", err))
				return
			}
			t.Log("fixture removed", strings.Fields(stmt)[1])
		})
	}
	for _, name := range []string{a, b} {
		setup("create database", "CREATE DATABASE "+name+" CHARACTER SET utf8mb4")
		cleanup("DROP DATABASE " + name)
		setup("create table", "CREATE TABLE "+name+".items (id INT PRIMARY KEY, label VARCHAR(160)) ENGINE=InnoDB")
		setup("seed", "INSERT INTO "+name+".items VALUES (1,'"+name+"')")
	}
	setup("create view", "CREATE VIEW "+a+".labels AS SELECT label FROM "+b+".items")
	account := "'" + id + "'@'%'"
	secret := "Aa9!" + rand.Text()
	setup("create reader", "CREATE USER "+account+" IDENTIFIED BY '"+secret+"'")
	cleanup("DROP USER " + account)
	setup("grant reader", "GRANT SELECT ON "+a+".* TO "+account)
	t.Setenv("MYSQL_TEST_READER_SECRET", secret)
	p := config.Profile{Address: cfg.Addr, User: user, PasswordEnv: "MYSQL_TEST_PASSWORD", Policy: config.Policy{Database: a, Databases: []string{a}, Allow: config.Permissions{Select: true}}, MaxOpen: 2, MaxRows: 500, MaxBytes: 524288, ConnectTimeout: 4 * time.Second, QueryTimeout: 6 * time.Second}
	both := p
	both.Databases = []string{a, b}
	both.Database = b
	both.Allow = config.Permissions{Select: true, Insert: true, Update: true, Delete: true, DDL: true}
	reader := both
	reader.User, reader.PasswordEnv, reader.Database = id, "MYSQL_TEST_READER_SECRET", a
	ddl := p
	ddl.Allow = config.Permissions{DDL: true}
	modes := p
	modes.MaxOpen = 1
	profiles := map[string]config.Profile{"single": p, "both": both, "reader": reader, "ddl": ddl, "modes": modes}
	pools := map[string]*profilePool{}
	for name, profile := range profiles {
		db, err := newProfilePool(profile)
		if err != nil {
			t.Fatal(err)
		}
		pools[name] = db
		t.Cleanup(func() { db.Close() })
	}
	// Set the mode before the first session check in a dedicated pool with a single connection.
	if _, err := pools["modes"].ExecContext(ctx, "SET SESSION sql_mode='ANSI_QUOTES,NO_BACKSLASH_ESCAPES'"); err != nil {
		t.Fatal("set fixture SQL mode")
	}
	var label string
	if err := pools["single"].QueryRowContext(ctx, "SELECT label FROM "+b+".items").Scan(&label); err != nil || label != b {
		t.Fatal("wide-account control failed")
	}
	t.Log("direct access to second database confirmed")
	server := newServer(&databaseRuntime{spec: config.Config{Profiles: profiles}, pools: pools, revision: 1})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "integration", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	for _, stmt := range []string{"UPDATE items SET label='unused' WHERE 1=0", "/* check */ CREATE TABLE missing_revision(id INT)"} {
		msg := callMCP(t, cs, "sql_execute", map[string]any{"profile": "both", "sql": stmt}, true)
		if !strings.Contains(msg, "REVISION_REQUIRED") {
			t.Fatal("write without revision", msg)
		}
	}
	call := func(name, sql string, deny bool, params ...string) string {
		t.Helper()
		args := map[string]any{"profile": name, "sql": sql, "revision": 1}
		if len(params) > 0 {
			args["params"] = params
		}
		out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "sql_execute", Arguments: args})
		if err != nil || len(out.Content) == 0 {
			t.Fatal("MCP call failed", name)
		}
		text := out.Content[0].(*mcp.TextContent).Text
		if out.IsError != deny {
			if out.IsError {
				t.Fatalf("%s rejected: %.140s", name, text)
			}
			t.Fatal("unexpected success", name)
		}
		return text
	}
	expect := func(name, sql, want string, params ...string) {
		t.Helper()
		var r result
		if err := json.Unmarshal([]byte(call(name, sql, false, params...)), &r); err != nil || len(r.Rows) != 1 || len(r.Rows[0]) == 0 || r.Rows[0][0] != want {
			t.Fatal("unexpected result", name)
		}
	}
	expect("modes", `SELECT CONCAT("label", 'a\', ?) FROM "`+a+`"."items"`, a+`a\!`, "!")
	if msg := call("modes", `SELECT 'a\' FROM "`+b+`"."items"`, true); !strings.Contains(msg, "PERMISSION_DENIED") {
		t.Fatal("expected denial under combined SQL modes")
	}
	expect("single", "SELECT SUM(j.v) FROM JSON_TABLE(?, '$[*]' COLUMNS(v INT PATH '$')) j", "3", "[1,2]")
	expect("single", "SELECT j.v FROM items i JOIN JSON_TABLE(JSON_ARRAY(i.label), '$[*]' COLUMNS(v VARCHAR(80) PATH '$')) j ON TRUE", a)
	derived := "SELECT j.v FROM (SELECT label FROM " + b + ".items LIMIT 1) d JOIN JSON_TABLE(JSON_ARRAY(d.label), '$[*]' COLUMNS(v VARCHAR(80) PATH '$')) j ON TRUE"
	expect("both", derived, b)
	if msg := call("single", derived, true); !strings.Contains(msg, "PERMISSION_DENIED") {
		t.Fatal("expected JSON_TABLE source denial")
	}
	t.Log("JSON_TABLE, parameter binding, direct database scope and combined session modes passed")
	const columns = "SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME='items' AND COLUMN_NAME='label'"
	expect("single", columns, "label", a)
	expect("reader", columns, "label", a)
	expect("both", columns, "label", b)
	expect("single", "SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='items'", "items")
	const viewColumns = "SELECT table_name,group_concat(column_name) FROM information_schema.columns WHERE table_schema=? AND table_name IN (SELECT table_name FROM information_schema.tables WHERE table_schema=? AND table_type='VIEW') GROUP BY table_name LIMIT 12"
	var found result
	if json.Unmarshal([]byte(call("single", viewColumns, false, a, a)), &found) != nil || len(found.Rows) != 1 || len(found.Rows[0]) != 2 || found.Rows[0][0] != "labels" || found.Rows[0][1] != "label" {
		t.Fatal("unexpected view or column list")
	}
	const viewJoin = "SELECT c.column_name FROM information_schema.columns c JOIN information_schema.views v ON c.table_name=v.table_name AND v.table_schema=? WHERE c.table_schema=?"
	expect("single", viewJoin, "label", a, a)
	expect("single", "SELECT table_name FROM information_schema.views WHERE table_schema=? AND view_definition IS NOT NULL AND definer IS NOT NULL AND security_type='DEFINER'", "labels", a)
	expect("single", "SELECT d.table_name FROM (SELECT table_name FROM information_schema.views WHERE table_schema=?) d", "labels", a)
	for _, stmt := range []string{viewColumns, viewJoin} {
		for _, args := range [][]string{{a, b}, {b, a}} {
			if msg := call("single", stmt, true, args...); !strings.Contains(msg, "PERMISSION_DENIED") || strings.Contains(msg, b) {
				t.Fatal("metadata source outside profile not rejected safely")
			}
		}
	}
	const unscoped = "SELECT * FROM information_schema.columns c JOIN information_schema.views v ON c.table_name=v.table_name WHERE c.table_schema=?"
	if msg := call("single", unscoped, true, a); !strings.Contains(msg, "METADATA_SCOPE_REQUIRED") || !strings.Contains(msg, "VIEWS") || !strings.Contains(msg, "TABLE_SCHEMA") {
		t.Fatal("missing metadata filter guidance")
	}
	if msg := call("reader", "SELECT * FROM "+b+".items", true); !strings.Contains(msg, "MYSQL_PERMISSION_DENIED") || !strings.Contains(msg, "1142") || !strings.Contains(msg, "SHOW FULL TABLES") {
		t.Fatal("missing MySQL permission guidance")
	}
	expect("reader", "SHOW FULL TABLES WHERE Table_type = 'VIEW'", "labels")
	expect("reader", "SELECT c.COLUMN_NAME FROM information_schema.COLUMNS c JOIN information_schema.TABLES t ON t.TABLE_SCHEMA=c.TABLE_SCHEMA AND t.TABLE_NAME=c.TABLE_NAME WHERE c.TABLE_SCHEMA=DATABASE() AND t.TABLE_SCHEMA=DATABASE() AND t.TABLE_TYPE='VIEW'", "label")
	expect("reader", "SELECT label FROM labels", b)
	if msg := call("single", "WITH v AS (SELECT * FROM information_schema.views WHERE table_schema=DATABASE()) SELECT * FROM v", true); !strings.Contains(msg, "SQL_UNSUPPORTED") || !strings.Contains(msg, "CTE") || !strings.Contains(msg, "Split") {
		t.Fatal("missing metadata compatibility guidance")
	}
	t.Log("view enumeration, definitions, nested scopes, joins and MySQL permission guidance passed")
	for _, spec := range []struct{ table, filter string }{
		{"SCHEMATA", "SCHEMA_NAME=?"},
		{"TABLES", "TABLE_SCHEMA=?"},
		{"VIEWS", "TABLE_SCHEMA=?"},
		{"COLUMNS", "TABLE_SCHEMA=?"},
		{"STATISTICS", "TABLE_SCHEMA=?"},
		{"TABLE_CONSTRAINTS", "TABLE_SCHEMA=?"},
		{"PARTITIONS", "TABLE_SCHEMA=?"},
		{"CHECK_CONSTRAINTS", "CONSTRAINT_SCHEMA=?"},
		{"KEY_COLUMN_USAGE", "TABLE_SCHEMA=? AND (REFERENCED_TABLE_SCHEMA IS NULL OR REFERENCED_TABLE_SCHEMA=DATABASE())"},
		{"REFERENTIAL_CONSTRAINTS", "CONSTRAINT_SCHEMA=? AND UNIQUE_CONSTRAINT_SCHEMA=DATABASE()"},
	} {
		stmt := "SELECT COUNT(*) FROM information_schema." + spec.table + " WHERE " + spec.filter
		call("single", stmt, false, a)
		if msg := call("single", stmt, true, b); !strings.Contains(msg, "PERMISSION_DENIED") {
			t.Fatal("wrong metadata denial", spec.table)
		}
	}
	call("single", columns, true, b)
	call("single", "SELECT * FROM information_schema.COLUMNS", true)
	call("single", "SELECT * FROM information_schema.PROCESSLIST", true)
	call("single", "SELECT * FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? OR 1=1", true, a)
	t.Log("scoped metadata and wide-account denials passed")
	expect("single", "SELECT label FROM labels", b)
	call("single", "SHOW CREATE TABLE items", false)
	call("single", "SHOW CREATE TABLE "+b+".items", true)
	if msg := call("single", "SELECT ?", true); !strings.Contains(msg, "INVALID_PARAMS") {
		t.Fatal("missing parameter diagnostic")
	}
	if msg := call("single", "SELECT * FROM absent_table", true); !strings.Contains(msg, "1146") {
		t.Fatal("missing table diagnostic")
	}
	expect("single", "SELECT label FROM items", a)
	expect("both", "SELECT label FROM items", b)
	expect("both", "SELECT x.label FROM "+a+".items x JOIN "+b+".items y ON x.id=y.id", a)
	expect("reader", "SELECT label FROM items", a)
	call("reader", "SELECT label FROM "+b+".items", true)
	for _, statement := range []string{
		"SELECT * FROM " + b + ".items",
		"SELECT * FROM items WHERE id IN (SELECT id FROM " + b + ".items)",
		"WITH c AS (SELECT * FROM " + b + ".items) SELECT * FROM c",
		"SELECT * FROM items UNION SELECT * FROM " + b + ".items",
		"SELECT 1; SELECT 2", "DELETE FROM items", "DROP TABLE items",
	} {
		var issue diagnostic
		if json.Unmarshal([]byte(call("single", statement, true)), &issue) != nil || (issue.Layer != "POLICY" && issue.Layer != "SQL") {
			t.Fatal("expected policy rejection")
		}
	}
	t.Log("default database, JOIN, isolation, read-only and reader checks passed")
	// The same broad account can only run DDL in the first database through this profile and lacks DELETE.
	call("ddl", `CREATE TABLE profiles (
		id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
		label VARCHAR(64) COMMENT '甲;乙', rating TINYINT UNSIGNED NOT NULL DEFAULT 0,
		CONSTRAINT valid_rating CHECK (rating <= 100),
		CONSTRAINT valid_label CHECK (label IS NULL OR CHAR_LENGTH(TRIM(label)) > 0)
	) ENGINE=InnoDB AUTO_INCREMENT=100000000 ROW_FORMAT=DYNAMIC STATS_AUTO_RECALC=1 STATS_SAMPLE_PAGES=5 COMMENT='配置'`, false)
	call("both", "INSERT INTO "+a+".profiles (label) VALUES (?)", false, "sample")
	expect("single", "SELECT id FROM profiles", "100000000")
	call("ddl", "CREATE INDEX idx_label ON profiles (label)", false)
	call("ddl", "ALTER TABLE profiles ADD INDEX idx_rating (rating), RENAME INDEX idx_label TO idx_name", false)
	call("ddl", "ALTER TABLE profiles ALTER COLUMN rating SET DEFAULT 1, AUTO_INCREMENT=200000000", false)
	call("both", "INSERT INTO "+a+".profiles (label) VALUES (?)", false, "next")
	expect("single", "SELECT rating FROM profiles WHERE id=200000000", "1")
	expect("single", "SHOW COLUMNS FROM profiles WHERE Field='label'", "label")
	expect("single", "SELECT REGEXP_REPLACE('a12', '[0-9]+', 'b')", "ab")
	expect("single", "SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='profiles' AND INDEX_NAME IN ('idx_name','idx_rating')", "2")
	for _, stmt := range []string{
		"CREATE TABLE " + b + ".blocked (id INT PRIMARY KEY) ROW_FORMAT=DYNAMIC",
		"ALTER TABLE " + b + ".items ADD INDEX idx_blocked (label)",
		"ALTER TABLE profiles MODIFY label VARCHAR(10)",
		"ALTER TABLE profiles ADD COLUMN blocked INT, DROP COLUMN label",
	} {
		if msg := call("ddl", stmt, true); !strings.Contains(msg, "PERMISSION_DENIED") {
			t.Fatal("expected DDL permission denial", msg)
		}
	}
	expect("both", "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=? AND TABLE_NAME='blocked'", "0", b)
	expect("both", "SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=? AND INDEX_NAME='idx_blocked'", "0", b)
	expect("single", "SELECT label FROM profiles WHERE id=100000000", "sample")
	call("both", "ALTER TABLE "+a+".profiles MODIFY label VARCHAR(100)", false)
	t.Log("scoped DDL, index equivalence, auto-increment values and compound denials passed")
	call("both", "CREATE TABLE "+a+".copied AS SELECT id FROM "+b+".items", false)
	call("both", "RENAME TABLE "+a+".copied TO "+a+".renamed", false)
	expect("single", "SELECT id FROM renamed", "1")
	call("both", "CREATE TABLE "+a+".similar LIKE "+b+".items", false)
	call("both", "ALTER TABLE "+a+".similar ADD FOREIGN KEY (id) REFERENCES "+b+".items(id)", false)
	call("both", "CREATE TABLE "+a+".shards(id INT) PARTITION BY HASH(id) PARTITIONS 2", false)
	for _, stmt := range []string{
		"RENAME TABLE renamed TO " + b + ".moved",
		"CREATE TABLE blocked LIKE " + b + ".items",
		"ALTER TABLE renamed ADD FOREIGN KEY (id) REFERENCES " + b + ".items(id)",
	} {
		if msg := call("ddl", stmt, true); !strings.Contains(msg, "PERMISSION_DENIED") {
			t.Fatal("expected DDL scope denial")
		}
	}
	call("both", "DROP TABLE "+a+".renamed,"+a+".similar,"+a+".shards", false)
	t.Log("table creation, rename, foreign key and partition checks passed")
	value := "中文 O'Reilly; -- ? \\ 💡"
	expect("single", "SELECT ?", value, value)
	setup("create payloads", "CREATE TABLE "+a+".payloads (txt MEDIUMTEXT, bin MEDIUMBLOB)")
	setup("seed payloads", "INSERT INTO "+a+".payloads VALUES (REPEAT('a',600000),REPEAT(0xff,410000))")
	if load := os.Getenv("MYSQL_TEST_LOAD"); load != "" {
		t.Run("load", func(t *testing.T) {
			testLocalLoad(t, cs, pools["single"], load)
		})
	}
	t.Run("oversized", func(t *testing.T) {
		for _, column := range []string{"txt", "bin", "txt", "bin"} {
			t.Run(column, func(t *testing.T) {
				t.Parallel()
				args := map[string]any{"profile": "single", "revision": 1, "sql": "SELECT " + column + " FROM payloads"}
				raw := callMCP(t, cs, "sql_execute", args, false)
				var r result
				if json.Unmarshal([]byte(raw), &r) != nil || !r.Truncated || len(r.Rows) != 0 || len(raw) > p.MaxBytes {
					t.Fatal("oversized result not truncated")
				}
			})
		}
	})
	expect("single", "SELECT 1", "1")
	call("both", "CREATE TABLE scratch (id INT PRIMARY KEY, label VARCHAR(160)) ENGINE=InnoDB", false)
	setup("create trigger", "CREATE TRIGGER "+b+".scratch_insert BEFORE INSERT ON "+b+".scratch FOR EACH ROW SET NEW.id=1")
	call("both", "INSERT INTO scratch VALUES (?,?)", false, "2", value)
	expect("both", "SELECT label FROM scratch WHERE id=?", value, "1")
	call("both", "UPDATE scratch SET label=? WHERE id=?", false, "updated", "1")
	expect("both", "SELECT label FROM scratch", "updated")
	call("both", "DELETE FROM scratch WHERE id=?", false, "1")
	expect("both", "SELECT COUNT(*) FROM scratch", "0")
	call("both", "DROP TABLE scratch", false)
	t.Log("bound special characters, CRUD and DDL passed")
	setup("cross-schema reference", "CREATE TABLE "+a+".child (id INT PRIMARY KEY, parent_id INT, FOREIGN KEY (parent_id) REFERENCES "+b+".items(id)) ENGINE=InnoDB")
	cleanup("DROP TABLE " + a + ".child")
	for _, spec := range []struct{ table, owner, ref string }{
		{"KEY_COLUMN_USAGE", "TABLE_SCHEMA", "REFERENCED_TABLE_SCHEMA"},
		{"REFERENTIAL_CONSTRAINTS", "CONSTRAINT_SCHEMA", "UNIQUE_CONSTRAINT_SCHEMA"},
	} {
		stmt := "SELECT " + spec.ref + " FROM information_schema." + spec.table + " WHERE TABLE_NAME='child' AND " + spec.owner + "=?"
		call("single", stmt, true, a)
		stmt += " AND " + spec.ref + "=?"
		call("single", stmt, true, a, b)
		expect("both", stmt, b, a, b)
	}
	t.Log("cross-schema foreign key metadata scoped to both databases")

	const firstID = "9223372036854775808"
	call("both", "CREATE TABLE "+b+".wide_ids (id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY) ENGINE=InnoDB AUTO_INCREMENT="+firstID, false)
	var write map[string]string
	raw := call("both", "INSERT INTO wide_ids VALUES (NULL)", false)
	if json.Unmarshal([]byte(raw), &write) != nil || write["lastInsertId"] != firstID {
		t.Fatal("unsigned insert ID lost precision")
	}
	expect("both", "SELECT id FROM wide_ids", firstID)
	t.Log("unsigned insert ID matches stored value")

	var supported int
	if err := admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.ENGINES WHERE ENGINE='MyISAM' AND SUPPORT IN ('YES','DEFAULT')").Scan(&supported); err != nil {
		t.Fatal(databaseError("check MyISAM support", err))
	}
	if supported == 0 {
		t.Log("skipping partial write check, MyISAM unavailable")
	} else {
		setup("create nontransactional table", "CREATE TABLE "+b+".partial_items (id INT PRIMARY KEY) ENGINE=MyISAM")
		raw := call("both", "INSERT INTO partial_items VALUES (1),(1),(2)", true)
		var d diagnostic
		if json.Unmarshal([]byte(raw), &d) != nil || d.MySQLCode != 1062 || !d.OutcomeUnknown || d.RetryCount != 0 {
			t.Fatal("partial write must report uncertainty without retry")
		}
		expect("both", "SELECT COUNT(*) FROM partial_items", "1")
		t.Log("partial write confirmed and reported as uncertain")
	}

	// Shorten only this session's idle timeout and compare connection IDs to distinguish reuse from reconnection.
	db := pools["single"]
	db.SetMaxOpenConns(1)
	connectionID := func() uint64 {
		t.Helper()
		var id uint64
		if err := db.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
			t.Fatal(databaseError("read connection ID", err))
		}
		return id
	}
	before := connectionID()
	expect("single", "SELECT 1", "1")
	if connectionID() != before {
		t.Fatal("healthy connection was not reused")
	}
	if _, err := db.ExecContext(ctx, "SET SESSION wait_timeout=1"); err != nil {
		t.Fatal(databaseError("set idle timeout", err))
	}
	time.Sleep(2 * time.Second)
	expect("single", "SELECT label FROM items", a)
	if connectionID() == before {
		t.Fatal("idle connection did not expire")
	}
	t.Log("session reused and query recovered after server idle timeout")

	t.Run("lostWriteReply", func(t *testing.T) {
		testLostWriteReply(t, cfg.Clone(), both, admin)
	})
	t.Run("blockedWrite", func(t *testing.T) {
		// Lock the row in a separate transaction so the write times out during execution.
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		tx, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(databaseError("begin", err))
		}
		defer tx.Rollback()
		var id int
		if err := tx.QueryRowContext(ctx, "SELECT id FROM "+b+".items WHERE id=1 FOR UPDATE").Scan(&id); err != nil {
			t.Fatal(databaseError("lock", err))
		}
		target := queryTarget{pool: pools["both"]}
		p := both
		p.QueryTimeout = time.Second
		revision := 1
		_, err = target.runQuery(ctx, p, executeInput{SQL: "UPDATE items SET label='pending' WHERE id=1", Revision: &revision})
		if err == nil {
			t.Fatal("blocked write unexpectedly succeeded")
		}
		d := toolDiagnostic(err)
		if d.Code != "QUERY_TIMEOUT" || !d.OutcomeUnknown || d.RetryCount != 0 {
			t.Fatal("unexpected blocked write diagnostic", d)
		}
	})
	t.Run("table permissions", func(t *testing.T) {
		writer := "'" + id + "w'@'%'"
		credential := "Aa9!" + rand.Text()
		setup("create test writer", "CREATE USER "+writer+" IDENTIFIED BY '"+credential+"'")
		cleanup("DROP USER " + writer)
		for _, db := range []string{a, b} {
			setup("grant test writer", "GRANT ALL ON "+db+".* TO "+writer)
			setup("create policy table", "CREATE TABLE "+db+".policy_items LIKE "+db+".items")
			setup("seed policy table", "INSERT INTO "+db+".policy_items VALUES (1,'"+db+"')")
		}
		setup("create dual control", "CREATE TABLE "+a+".`dual` LIKE "+a+".items")
		setup("seed dual control", "INSERT INTO "+a+".`dual` VALUES (1,'real table')")
		setup("create sink", "CREATE TABLE "+a+".sink LIKE "+a+".items")
		testLocalTables(t, admin, port, id+"w", credential, a, b)
	})
	t.Run("reload", func(t *testing.T) {
		testLocalReload(t, reader, port, secret)
	})
}

// Keep SQL slots busy including SDK encoding, transport and decoding. Run separately to measure peak memory.
func testLocalLoad(t *testing.T, cs *mcp.ClientSession, db *profilePool, load string) {
	query := "SELECT 1"
	minBytes := 1
	switch load {
	case "small":
	case "large":
		query, minBytes = "SELECT LEFT(txt, 491520) FROM payloads", 480<<10
	default:
		t.Fatal("MYSQL_TEST_LOAD must be small or large")
	}
	db.SetMaxOpenConns(4)
	defer db.SetMaxOpenConns(2)
	var completed atomic.Int64
	var workers sync.WaitGroup
	start := time.Now()
	until := start.Add(30 * time.Second)
	for range maxSQLCalls {
		workers.Go(func() {
			args := map[string]any{"profile": "single", "revision": 1, "sql": query}
			for time.Now().Before(until) {
				out, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "sql_execute", Arguments: args})
				if err != nil || out.IsError || len(out.Content) == 0 {
					t.Error("load query failed")
					return
				}
				body := out.Content[0].(*mcp.TextContent).Text
				if len(body) < minBytes || !strings.HasSuffix(body, `"truncated":false}`) {
					t.Error("unexpected load result")
					return
				}
				completed.Add(1)
			}
		})
	}
	var stats runtime.MemStats
	var peak uint64
	for time.Now().Before(until) {
		time.Sleep(100 * time.Millisecond)
		runtime.ReadMemStats(&stats)
		peak = max(peak, stats.HeapAlloc)
	}
	workers.Wait()
	t.Logf("%s workers=%d elapsed=%s completed=%d sampledHeapPeak=%d", load, maxSQLCalls, time.Since(start), completed.Load(), peak)
	if completed.Load() == 0 {
		t.Fatal("load produced no results")
	}
}

// Drop the next reply after warmup to simulate a lost acknowledgment after autocommit.
type lostReplyConn struct {
	net.Conn
	drop *atomic.Bool
}

func (c lostReplyConn) Read(buf []byte) (int, error) {
	n, err := c.Conn.Read(buf)
	if n > 0 && c.drop.Swap(false) {
		c.Close()
		return 0, io.EOF
	}
	return n, err
}

func testLostWriteReply(t *testing.T, cfg *mysql.Config, p config.Profile, admin *sql.DB) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	table := p.Database + ".write_log"
	if _, err := admin.ExecContext(ctx, "CREATE TABLE "+table+" (n INT) ENGINE=InnoDB"); err != nil {
		t.Fatal(databaseError("create write log", err))
	}
	var drop atomic.Bool
	cfg.DBName, cfg.Collation, cfg.Logger = p.Database, "utf8mb4_unicode_ci", &mysql.NopLogger{}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return lostReplyConn{conn, &drop}, nil
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal("invalid test connector")
	}
	db := &profilePool{DB: sql.OpenDB(sessionConnector{Connector: connector, connectTimeout: p.ConnectTimeout})}
	defer db.Close()
	db.SetMaxOpenConns(1)
	target := queryTarget{pool: db}
	if _, err := target.runQuery(ctx, p, executeInput{SQL: "SELECT 1"}); err != nil {
		t.Fatal(err)
	}
	drop.Store(true)
	revision := 1
	_, err = target.runQuery(ctx, p, executeInput{SQL: "INSERT INTO write_log VALUES (1)", Revision: &revision})
	if err == nil || drop.Load() {
		t.Fatal("write reply was not lost")
	}
	d := toolDiagnostic(err)
	if !d.OutcomeUnknown || d.RetryCount != 0 || d.Code != "CONNECTION_LOST" {
		t.Fatal("unexpected write diagnostic", d)
	}
	var count int
	if err := admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != 1 {
		t.Fatal("expected exactly one committed row")
	}
}

func testLocalReload(t *testing.T, p config.Profile, port, secret string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Use the temporary reader in YAML. Reload replaces the original single-connection pool.
	path := filepath.Join(t.TempDir(), "db.yaml")
	body := "databases:\n  local: {host: 127.0.0.1, port: " + port + ", database: " + p.Database + ", user: " + p.User + ", password: '" + secret + "'}\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	p.MaxOpen = 1
	rt := newRuntime(config.Config{Profiles: map[string]config.Profile{"local": p}, YAMLPath: path})
	defer rt.close()
	db := rt.pools["local"]
	if db == nil {
		t.Fatal(rt.unavailable("local"))
	}
	held, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(databaseError("borrow", err))
	}
	defer held.Close()
	old := rt.revision
	input := executeInput{Profile: "local", Revision: &old, SQL: "SELECT label FROM items"}
	done := make(chan error, 1)
	go func() {
		_, err := rt.execute(ctx, input)
		done <- err
	}()
	for db.Stats().WaitCount == 0 {
		select {
		case err := <-done:
			t.Fatal("query did not queue", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	out, err := rt.reload(ctx, reloadInput{})
	if err != nil || !out.ConnectionVerified || out.Revision != old+1 {
		t.Fatal("reload failed", err)
	}
	if err := <-done; err != configurationChanged {
		t.Fatal("queued query survived reload", err)
	}
	if err := held.PingContext(ctx); err != nil {
		t.Fatal("borrowed connection interrupted")
	}
	input.Revision = &out.Revision
	res, err := rt.execute(ctx, input)
	if err != nil || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, p.Database) {
		t.Fatal("new revision could not read expected database", err)
	}
}

// 用两库权限均高于 MCP 的临时账号核对 SQL、持久化结果和同会话重载。
func testLocalTables(t *testing.T, admin *sql.DB, port, user, password, a, b string) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	base := "databases:\n  local:\n    host: 127.0.0.1\n    port: " + port + "\n    user: " + user + "\n    password: '" + password + "'\n    database: [" + a + ", " + b + "]\n"
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(base+body), 0600); err != nil {
			t.Fatal("cannot write test file")
		}
	}
	const groups = "    tablePermissions:\n"
	rules := groups + "      - permissions: [select, update]\n        tables: {" + a + ": [policy_items]}\n" +
		"      - permissions: [insert]\n        tables: {" + a + ": [sink]}\n" +
		"      - permissions: []\n        tables: {" + b + ": [policy_items]}\n" +
		"      - permissions: [ddl, insert, delete]\n        tables: {" + a + ": [ct], " + b + ": [fk_child]}\n"
	write(rules)
	spec, err := config.LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	rt := newRuntime(spec)
	defer rt.close()
	var lower int
	if err := admin.QueryRowContext(ctx, "SELECT @@lower_case_table_names").Scan(&lower); err != nil {
		t.Fatal("server name mode unavailable")
	}
	t.Log("lower_case_table_names", lower)
	var original string
	if err := rt.pools["local"].QueryRowContext(ctx, "SELECT label FROM "+b+".policy_items").Scan(&original); err != nil {
		t.Fatal(databaseError("control", err))
	} else if original != b {
		t.Fatal("wide grant not confirmed")
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := newServer(rt).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "policy", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	revision := rt.revision
	exec := func(q, want string, params ...string) string {
		t.Helper()
		input := map[string]any{"profile": "local", "revision": revision, "sql": q}
		if len(params) > 0 {
			input["params"] = params
		}
		msg := callMCP(t, cs, "sql_execute", input, want != "")
		var d diagnostic
		if want != "" && (json.Unmarshal([]byte(msg), &d) != nil || d.Code != want) {
			t.Errorf("%s: expected %s, got %.180s", q, want, msg)
		}
		return msg
	}
	// 核对真实返回的对象，防止误将空结果当作枚举成功。
	discover := func(q, name string, params ...string) {
		t.Helper()
		var got result
		if json.Unmarshal([]byte(exec(q, "", params...)), &got) != nil {
			t.Fatal("invalid discovery response")
		}
		for _, row := range got.Rows {
			if len(row) > 0 && row[0] == name {
				return
			}
		}
		t.Fatalf("expected %s in discovery result for %s", name, q)
	}
	for _, q := range []string{
		"SELECT label FROM policy_items",
		"SELECT label FROM labels",
		"WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<3) SELECT * FROM r",
		"SELECT * FROM policy_items x JOIN " + b + ".items y ON x.id=y.id",
		"WITH sink AS (SELECT * FROM policy_items) SELECT * FROM sink",
		"SELECT j.n FROM JSON_TABLE('[1]', '$[*]' COLUMNS(n INT PATH '$')) j",
		"WITH chosen AS (SELECT * FROM policy_items) SELECT * FROM chosen",
		"SELECT * FROM (SELECT id FROM policy_items) d JOIN policy_items x ON x.id=d.id",
		"UPDATE policy_items i JOIN (SELECT 1 AS id) x ON i.id=x.id SET i.label='changed'",
		"INSERT INTO sink SELECT * FROM policy_items",
		"CREATE TABLE ct AS SELECT * FROM policy_items", "DROP TABLE ct",
		"SHOW COLUMNS FROM policy_items", "EXPLAIN SELECT * FROM policy_items",
	} {
		exec(q, "")
	}
	const meta = "SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME=?"
	exec(meta, "", a, "policy_items")
	if lower != 0 {
		exec("SELECT * FROM "+b+".POLICY_ITEMS", "PERMISSION_DENIED")
	}
	// 语法和数据库权限均允许时，确认 MCP 仍拒绝无法定位的写目标。
	const ambiguous = "UPDATE policy_items i JOIN (SELECT 1 AS n) d ON d.n=i.id SET label='unexpected'"
	stmt, err := rt.pools["local"].PrepareContext(ctx, ambiguous)
	if err != nil {
		t.Fatal(databaseError("prepare control", err))
	}
	stmt.Close()
	exec(ambiguous, "SQL_UNSUPPORTED")
	exec("SELECT * FROM missing_table", "MYSQL_ERROR")
	// 同名父表在默认库可读，在子表库禁读。用真实的外键元数据核对 MySQL 的解析结果。
	child := b + ".fk_child"
	fk := "FOREIGN KEY (id) REFERENCES policy_items(id)"
	create := "CREATE TABLE " + child + " (id INT, " + fk + ") ENGINE=InnoDB"
	if _, err := rt.pools["local"].ExecContext(ctx, create); err != nil {
		t.Fatal(databaseError("foreign key control", err))
	}
	var parent string
	const parentQuery = "SELECT REFERENCED_TABLE_SCHEMA FROM information_schema.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA=? AND TABLE_NAME='fk_child' AND REFERENCED_TABLE_NAME='policy_items'"
	if err := admin.QueryRowContext(ctx, parentQuery, b).Scan(&parent); err != nil || parent != b {
		t.Fatal("unexpected implicit foreign key database")
	}
	exec("DROP TABLE "+child, "")
	exec(create, "PERMISSION_DENIED")
	exec("CREATE TABLE "+child+" (id INT) ENGINE=InnoDB", "")
	exec("ALTER TABLE "+child+" ADD "+fk, "PERMISSION_DENIED")
	exec("ALTER TABLE "+child+" ADD FOREIGN KEY (id) REFERENCES "+a+".policy_items(id)", "")
	if err := admin.QueryRowContext(ctx, parentQuery, b).Scan(&parent); err != nil || parent != a {
		t.Fatal("unexpected explicit foreign key database")
	}
	exec("DROP TABLE "+child, "")
	discover("SHOW TABLES", "sink")
	discover("SHOW FULL TABLES FROM "+b, "policy_items")
	discover("SHOW TABLE STATUS FROM "+b, "policy_items")
	discover(meta, "label", b, "policy_items")
	discover("SELECT TABLE_NAME FROM information_schema.tables WHERE table_schema=DATABASE()", "sink")
	discover("SELECT c.column_name FROM information_schema.columns c JOIN information_schema.views v ON c.table_name=v.table_name WHERE c.table_schema=? AND v.table_schema=?", "label", a, a)
	exec("SELECT TABLE_NAME FROM information_schema.tables", "METADATA_SCOPE_REQUIRED")
	exec("SELECT TABLE_NAME FROM information_schema.tables WHERE table_schema=?", "PERMISSION_DENIED", "outside")
	exec("SHOW TABLES FROM outside", "PERMISSION_DENIED")
	for _, q := range []string{
		"SELECT * FROM " + b + ".policy_items", "SELECT * FROM sink", "SHOW CREATE TABLE " + b + ".policy_items",
		"SELECT label FROM policy_items WHERE EXISTS (SELECT 1 FROM " + b + ".policy_items)",
		"SELECT * FROM policy_items UNION SELECT * FROM " + b + ".policy_items",
		"WITH x AS (SELECT * FROM " + b + ".policy_items) SELECT * FROM x",
		"UPDATE policy_items SET label='forbidden' WHERE EXISTS (SELECT 1 FROM " + b + ".policy_items)",
		"DELETE FROM policy_items", "INSERT INTO sink SELECT * FROM " + b + ".policy_items",
		"UPDATE " + b + ".policy_items SET label='forbidden'", "SELECT * FROM policy_items a JOIN " + b + ".policy_items b ON a.id=b.id",
	} {
		prepared, err := rt.pools["local"].PrepareContext(ctx, q)
		if err != nil {
			t.Fatalf("MySQL control %s: %v", q, databaseError("prepare control", err))
		}
		prepared.Close()
		exec(q, "PERMISSION_DENIED")
	}
	var label string
	for _, q := range []string{"SELECT label FROM " + a + ".sink", "SELECT label FROM " + a + ".policy_items"} {
		if err := admin.QueryRowContext(ctx, q).Scan(&label); err != nil || label != "changed" {
			t.Fatal("write mismatch")
		}
	}
	if err := admin.QueryRowContext(ctx, "SELECT label FROM "+b+".policy_items").Scan(&label); err != nil || label != b {
		t.Fatal("denied table changed")
	}
	write(rules + "      - permissions: [bad]\n        tables: {" + a + ": [policy_items]}\n")
	// 磁盘上已有无效改动。定向重连仍应使用已生效的配置和全新的物理连接。
	connectionID := func() int64 {
		t.Helper()
		var id int64
		if err := rt.pools["local"].QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&id); err != nil {
			t.Fatal(databaseError("connection", err))
		}
		return id
	}
	before := connectionID()
	raw := callMCP(t, cs, "reload_database", map[string]any{"profile": "local", "revision": revision}, false)
	var refreshed reloadResult
	if json.Unmarshal([]byte(raw), &refreshed) != nil || refreshed.Reconnected != "local" || refreshed.Revision != revision || connectionID() == before {
		t.Fatal("targeted reconnect did not refresh the physical connection at the same revision")
	}
	exec("SELECT * FROM "+b+".policy_items", "PERMISSION_DENIED")
	t.Log("targeted reconnect preserved policy and revision with pending YAML edits")
	msg := callMCP(t, cs, "reload_database", map[string]any{}, true)
	if !strings.Contains(msg, "UNKNOWN_PERMISSION") || !strings.Contains(msg, "DUPLICATE_TABLE_PERMISSION") || strings.Contains(msg, password) || rt.revision != revision {
		t.Fatal("unexpected invalid reload response")
	}
	exec("SELECT * FROM "+b+".policy_items", "PERMISSION_DENIED")
	exec("SELECT * FROM policy_items", "")
	if lower != 0 {
		oldPool := rt.pools["local"]
		write(rules + "      - permissions: []\n        tables: {" + a + ": [POLICY_ITEMS]}\n")
		msg = callMCP(t, cs, "reload_database", map[string]any{}, true)
		var d diagnostic
		if json.Unmarshal([]byte(msg), &d) != nil || d.Code != "RELOAD_FAILED" || len(d.Issues) != 1 || strings.Contains(msg, password) {
			t.Fatal("invalid case conflict diagnostic")
		}
		issue := d.Issues[0]
		if issue.Code != "TABLE_NAME_CONFLICT" || issue.Path != "databases.local.tablePermissions[4].tables."+a+"[0]" || issue.Line != 18 || issue.RelatedLine != 10 || issue.Column == 0 || issue.Hint == "" {
			t.Fatal("incorrect conflict location", issue)
		}
		if rt.revision != revision || rt.pools["local"] != oldPool {
			t.Fatal("case conflict replaced the active configuration")
		}
		exec("UPDATE PoLiCy_ItEmS AS x SET X.label='after rollback' WHERE X.id=1", "")
		discover("SELECT label FROM POLICY_ITEMS", "after rollback")
		exec("UPDATE "+b+".POLICY_ITEMS SET label='forbidden'", "PERMISSION_DENIED")
		exec("SELECT * FROM "+b+".POLICY_ITEMS", "PERMISSION_DENIED")
	}
	name := "policy_items"
	if lower != 0 {
		name = "PoLiCy_ItEmS"
	}
	write("    permissions: []\n" + groups + "      - permissions: [select]\n        tables: {" + b + ": [" + name + "]}\n")
	msg = callMCP(t, cs, "reload_database", map[string]any{}, false)
	if !strings.Contains(msg, "tablePermissions") || rt.revision != revision+1 {
		t.Fatal("reload did not apply")
	}
	exec("SELECT * FROM policy_items", "CONFIGURATION_CHANGED")
	revision = rt.revision
	discover("SHOW TABLES", "policy_items")
	discover("SELECT TABLE_NAME FROM information_schema.tables WHERE table_schema=DATABASE()", "policy_items")
	exec("SELECT * FROM policy_items", "PERMISSION_DENIED")
	exec("SELECT * FROM "+b+".policy_items", "")
	discover("SELECT DATABASE()", a)
	discover("SELECT 1", "1")
	discover("SELECT 1 FROM DUAL", "1")
	discover("SELECT label,(SELECT 1) FROM "+b+".policy_items", b)
	discover("WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<3) SELECT MAX(x) FROM n", "3")
	discover("WITH picked AS (SELECT label FROM "+b+".policy_items) SELECT * FROM picked", b)
	if lower != 0 {
		discover("WITH picked AS (SELECT label FROM "+b+".POLICY_ITEMS) SELECT * FROM PICKED", b)
		discover("WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM N WHERE x<3) SELECT MAX(x) FROM N", "3")
		exec("UPDATE "+b+".POLICY_ITEMS SET label='forbidden'", "PERMISSION_DENIED")
		exec("SELECT * FROM POLICY_ITEMS", "PERMISSION_DENIED")
	}
	for _, q := range []string{
		"SELECT label FROM `dual`", "SELECT label FROM " + a + ".dual", "SELECT (SELECT label FROM " + a + ".`dual`)",
		"SELECT (SELECT label FROM policy_items)", "WITH policy_items AS (SELECT 1) SELECT * FROM " + a + ".policy_items",
		"WITH picked AS (SELECT * FROM policy_items) SELECT * FROM picked", "SHOW CREATE TABLE policy_items",
	} {
		prepared, err := rt.pools["local"].PrepareContext(ctx, q)
		if err != nil {
			t.Fatalf("MySQL control %s: %v", q, databaseError("prepare control", err))
		}
		prepared.Close()
		exec(q, "PERMISSION_DENIED")
	}
	if err := admin.QueryRowContext(ctx, "SELECT label FROM "+b+".policy_items").Scan(&label); err != nil || label != b {
		t.Fatal("denied mixed case write changed data")
	}
	t.Log("wide grants, read/write targets, metadata, effective writes, rollback and revocation passed")
}
