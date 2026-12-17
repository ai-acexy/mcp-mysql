package query

import (
	"strings"
	"testing"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

func TestParserInput(t *testing.T) {
	for _, sql := range []string{"SELECT 1 for /* x */ UpDate", "SELECT 1 LOCK\nIN SHARE MODE", "SELECT @v", "SELECT 1 INTO OUTFILE 'x'", "/* only */;"} {
		if _, _, err := new(authorization).parserInput(sql, ""); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
	for _, sql := range []string{"SELECT 'for update', 'load_file('", "SELECT (1) /* ok */;", "SELECT 1 AS `references`"} {
		if got, markers, err := new(authorization).parserInput(sql, ""); err != nil || got != strings.TrimSuffix(sql, ";") || markers != 0 {
			t.Errorf("%q: got %q, %d placeholders, %v", sql, got, markers, err)
		}
	}
	const sql = `SELECT "a?", 'a\b', ?; /* ? */`
	got, markers, err := new(authorization).parserInput(sql, "ANSI_QUOTES,NO_BACKSLASH_ESCAPES")
	if err != nil || got != "SELECT `a?`, 'a\\\\b', ?" || markers != 1 {
		t.Errorf("normalized %q, %d placeholders, %v", got, markers, err)
	}
}

func TestReadOnlyStatements(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{Select: true}}
	valid := []string{
		"SELECT '甲;乙'; # trailing",
		"# note\nSELECT 1 AS `a-b`",
		"/* leading */ EXPLAIN FORMAT=JSON SELECT 1",
		"WITH q AS (SELECT JSON_EXTRACT('{}', '$.k')) SELECT * FROM q",
		"SHOW TABLE STATUS", "DESCRIBE `a;b`",
		"SELECT 'can''t', \"abc\"",
	}
	for _, sql := range valid {
		if _, err := Authorize(sql, "", p); err != nil {
			t.Errorf("%q: %v", sql, err)
		}
	}
	invalid := []string{"", "SELECT 1; SELECT 2", "DELIMITER //", "SELECT 1 \\G", "SELECT 'x", "EXPLAIN ANALYZE SELECT 1", "DELETE FROM t",
		"SELECT sleep /* x */ (1)", "SELECT get_lock('a', 1)", "SELECT release_lock('a')", "SELECT release_all_locks()", "SELECT load_file('x')", "SELECT benchmark(1, 1)",
		"SELECT 1 FOR UPDATE", "WITH a AS (SELECT 1) UPDATE t SET x=2"}
	for _, sql := range invalid {
		if _, err := Authorize(sql, "", p); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}
