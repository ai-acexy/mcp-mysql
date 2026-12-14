package query

import (
	"github.com/ai-acexy/mcp-mysql/internal/config"
	"strings"
	"testing"
)

func TestMatrix(t *testing.T) {
	const (
		sel = 1
		ins = 2
		upd = 4
		del = 8
		ddl = 16
	)
	for mask := 0; mask < 32; mask++ {
		p := config.Profile{Database: "orders", Databases: []string{"orders", "users"}, Allow: config.Permissions{Select: mask&sel != 0, Insert: mask&ins != 0, Update: mask&upd != 0, Delete: mask&del != 0, DDL: mask&ddl != 0}}
		for sql, need := range map[string]int{
			"SELECT * FROM orders.t JOIN users.u ON t.id=u.id":      sel,
			"INSERT INTO t VALUES (?)":                              ins,
			"INSERT INTO t SELECT * FROM users.u":                   ins | sel,
			"INSERT INTO t VALUES (?) ON DUPLICATE KEY UPDATE id=?": ins | upd,
			"REPLACE INTO t VALUES (1)":                             ins | del,
			"UPDATE t SET id=? WHERE id=?":                          upd,
			"UPDATE t SET id=(SELECT MAX(id) FROM users.u)":         upd | sel,
			"DELETE FROM t WHERE id=?":                              del,
			"CREATE TABLE users.x(id INT)":                          ddl,
			"ALTER TABLE t ADD COLUMN x INT":                        ddl,
			"DROP TABLE t":                                          ddl | del,
			"TRUNCATE TABLE t":                                      ddl | del,
		} {
			_, err := Authorize(sql, "", p, make([]string, strings.Count(sql, "?"))...)
			if (err == nil) != (mask&need == need) {
				t.Fatalf("mask %d: %s: %v", mask, sql, err)
			}
		}
	}
}
func TestBoundaries(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders", "users"}, Allow: config.Permissions{Select: true, Insert: true, Update: true, Delete: true, DDL: true}}
	for _, sql := range []string{
		"SELECT * FROM outside.t",
		"SELECT * FROM `outside`.`a.b`",
		"SELECT 1 UNION SELECT id FROM outside.t",
		"SELECT * FROM orders.t WHERE id IN (SELECT id FROM outside.t)",
		"WITH c AS (SELECT * FROM outside.t) SELECT * FROM c",
		"SELECT outside.fn(1)", "SHOW DATABASES", "SHOW TABLES FROM outside", "SHOW COLUMNS FROM t FROM outside", "DESC outside.t", "EXPLAIN SELECT * FROM outside.t",
		"USE users", "SELECT 1; DELETE FROM t", "SELECT 1 /*! UNION SELECT 2 */", "SELECT @secret", "SELECT LOAD_FILE(?)", "SELECT 1 INTO OUTFILE 'file'",
		"UPDATE outside.t SET id=1", "INSERT INTO orders.t SELECT * FROM outside.t", "CREATE TABLE outside.t(id INT)", "DROP DATABASE users", "DROP TABLE orders.t, outside.t", "ALTER TABLE t RENAME TO outside.t", "CREATE TABLE t (id INT REFERENCES outside.u(id))", "CREATE TABLE t AS SELECT * FROM outside.t",
	} {
		if _, err := Authorize(sql, "", p, make([]string, strings.Count(sql, "?"))...); err == nil {
			t.Errorf("accepted %s", sql)
		}
	}
	for _, sql := range []string{"SELECT 'outside.t;甲乙', 'can''t', ?", "SELECT * FROM `orders`.`a``b`", "SELECT 1 /* outside.t */;", "WITH c AS (SELECT * FROM users.u) SELECT * FROM c"} {
		_, err := Authorize(sql, "", p, make([]string, strings.Count(sql, "?"))...)
		if err != nil {
			t.Error(sql, err)
		}
	}
	if _, err := Authorize(`SELECT * FROM "outside"."t"`, "ANSI_QUOTES", p); err == nil {
		t.Error("ANSI_QUOTES")
	}
	if _, err := Authorize(`SELECT 'x\'; SELECT 2`, "NO_BACKSLASH_ESCAPES", p); err == nil {
		t.Error("NO_BACKSLASH_ESCAPES")
	}
}

func TestModesAndSpecialCharacters(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders", "用户库"}, Allow: config.Permissions{Select: true}}
	modes := "ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION"
	for _, tc := range []struct{ sql, mode string }{
		{"SELECT * FROM `用户库`.`a.b` WHERE name=?", modes},
		{`SELECT "col" FROM "orders"."a.b"`, "ANSI_QUOTES"},
		{`SELECT 'a\b', 'it''s ok; -- /* */', ?`, "NO_BACKSLASH_ESCAPES"},
		{"SELECT * FROM orders.t WHERE name=? AND id=?", ""},
	} {
		if _, err := Authorize(tc.sql, tc.mode, p, make([]string, strings.Count(tc.sql, "?"))...); err != nil {
			t.Errorf("%s: %v", tc.sql, err)
		}
	}
}

func TestPermissionError(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{Select: true, Insert: true}}
	for sql, need := range map[string]string{"UPDATE t SET id=1": "UPDATE", "REPLACE INTO t VALUES (1)": "DELETE", "CREATE TABLE t (id INT)": "DDL", "SELECT * FROM secret.t": "permitted scope"} {
		_, err := Authorize(sql, "", p, make([]string, strings.Count(sql, "?"))...)
		if err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") || !strings.Contains(err.Error(), need) || strings.Contains(err.Error(), "secret") {
			t.Error(err)
		}
	}
}

func TestPlaceholderCount(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{Select: true}}
	const stmt = "SELECT '?' AS literal, ? AS value /* ? */"
	for n := 0; n <= 2; n++ {
		_, err := Authorize(stmt, "", p, make([]string, n)...)
		if n == 1 && err != nil || n != 1 && (err == nil || !strings.Contains(err.Error(), "INVALID_PARAMS")) {
			t.Errorf("count %d: %v", n, err)
		}
	}
}

func BenchmarkAuthorize(b *testing.B) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{Select: true}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Authorize("SELECT a.id FROM items a JOIN stock s ON a.id=s.id WHERE a.id=?", "", p, "1"); err != nil {
			b.Fatal(err)
		}
	}
}
