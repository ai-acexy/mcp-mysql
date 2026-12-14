//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net"
	"os"
	"strings"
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

// 只在明确指定的本机测试实例创建随机命名的库和账号，不接触已有业务表。
func TestLocalMySQL(t *testing.T) {
	port := os.Getenv("MYSQL_TEST_PORT")
	user := os.Getenv("MYSQL_TEST_USER")
	password := os.Getenv("MYSQL_TEST_PASSWORD")
	if port == "" || user == "" || password == "" {
		t.Skip("local integration settings missing")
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
	p := config.Profile{Address: cfg.Addr, User: user, PasswordEnv: "MYSQL_TEST_PASSWORD", Database: a, Databases: []string{a}, Allow: config.Permissions{Select: true}, MaxOpen: 2, MaxRows: 500, MaxBytes: 524288, ConnectTimeout: 4 * time.Second, QueryTimeout: 6 * time.Second}
	both := p
	both.Databases = []string{a, b}
	both.Database = b
	both.Allow = config.Permissions{Select: true, Insert: true, Update: true, Delete: true, DDL: true}
	reader := both
	reader.User, reader.PasswordEnv, reader.Database = id, "MYSQL_TEST_READER_SECRET", a
	profiles := map[string]config.Profile{"single": p, "both": both, "reader": reader}
	pools := map[string]*profilePool{}
	for name, profile := range profiles {
		db, err := pool(profile)
		if err != nil {
			t.Fatal(err)
		}
		pools[name] = db
		t.Cleanup(func() { db.Close() })
	}
	var label string
	if err := pools["single"].QueryRowContext(ctx, "SELECT label FROM "+b+".items").Scan(&label); err != nil || label != b {
		t.Fatal("wide-account control failed")
	}
	t.Log("direct access to second database confirmed")
	server := newServer(&databaseRuntime{spec: config.Config{Profiles: profiles}, dbs: pools, revision: 1})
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
	const columns = "SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=? AND TABLE_NAME='items' AND COLUMN_NAME='label'"
	expect("single", columns, "label", a)
	expect("reader", columns, "label", a)
	expect("both", columns, "label", b)
	expect("single", "SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='items'", "items")
	for _, spec := range []struct{ table, filter string }{
		{"SCHEMATA", "SCHEMA_NAME=?"},
		{"TABLES", "TABLE_SCHEMA=?"},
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
	value := "中文 O'Reilly; -- ? \\ 💡"
	expect("single", "SELECT ?", value, value)
	setup("create payloads", "CREATE TABLE "+a+".payloads (txt MEDIUMTEXT, bin MEDIUMBLOB)")
	setup("seed payloads", "INSERT INTO "+a+".payloads VALUES (REPEAT('a',600000),REPEAT(0xff,410000))")
	for _, sql := range []string{"SELECT txt FROM payloads", "SELECT bin FROM payloads"} {
		var r result
		raw := call("single", sql, false)
		if json.Unmarshal([]byte(raw), &r) != nil || !r.Truncated || len(r.Rows) != 0 || len(raw) > p.MaxBytes {
			t.Fatal("oversized result not truncated")
		}
	}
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
}
