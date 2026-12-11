package query

import "testing"

func TestCheck(t *testing.T) {
	valid := []string{
		"SELECT '甲;乙'; # trailing",
		"# note\nSELECT 1 AS `a-b`",
		"/* leading */ EXPLAIN FORMAT=JSON SELECT 1",
		"WITH q AS (SELECT JSON_EXTRACT('{}', '$.k')) SELECT * FROM q",
		"SHOW TABLE STATUS", "DESCRIBE `a;b`",
		"SELECT 'can''t', \"abc\"",
	}
	for _, sql := range valid {
		if err := Check(sql, ""); err != nil {
			t.Errorf("%q: %v", sql, err)
		}
	}
	invalid := []string{"", "SELECT 1; SELECT 2", "DELIMITER //", "SELECT 1 \\G", "SELECT 'x", "EXPLAIN ANALYZE SELECT 1", "DELETE FROM t",
		"SELECT 1 FOR UPDATE", "WITH a AS (SELECT 1) UPDATE t SET x=2"}
	for _, sql := range invalid {
		if err := Check(sql, ""); err == nil {
			t.Errorf("accepted %q", sql)
		}
	}
}
