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
			"INSERT INTO t VALUES ((SELECT MAX(id) FROM users.u))":  ins | sel,
			"UPDATE t SET x=(SELECT MAX(id) FROM users.u)":          upd | sel,
			"DELETE FROM t WHERE id IN (SELECT id FROM users.u)":    del | sel,
			"WITH c AS (SELECT 1) SELECT * FROM c":                  sel,
			"EXPLAIN SELECT * FROM t":                               sel,
			"DESCRIBE t":                                            sel,
			"INSERT INTO t VALUES (?) ON DUPLICATE KEY UPDATE id=?": ins | upd,
			"REPLACE INTO t VALUES (1)":                             ins | del,
			"UPDATE t SET id=? WHERE id=?":                          upd,
			"UPDATE t SET id=(SELECT MAX(id) FROM users.u)":         upd | sel,
			"DELETE FROM t WHERE id=?":                              del,
			"CREATE TABLE users.x(id INT)":                          ddl,
			"ALTER TABLE t ADD COLUMN x INT":                        ddl,
			"CREATE INDEX idx ON t (id)":                            ddl,
			"ALTER TABLE t ADD INDEX idx (id)":                      ddl,
			"ALTER TABLE t ADD UNIQUE KEY uk (id), COMMENT='x'":     ddl,
			"ALTER TABLE t MODIFY COLUMN x INT":                     ddl | del,
			"ALTER TABLE t CHANGE COLUMN x y BIGINT":                ddl | del,
			"ALTER TABLE t ADD KEY k(x), DROP COLUMN b":             ddl | del,
			"ALTER TABLE t CONVERT TO CHARACTER SET utf8mb4":        ddl | del,
			"ALTER TABLE t ENGINE=InnoDB":                           ddl | del,
			"ALTER TABLE t AUTO_INCREMENT=100000000":                ddl,
			"SHOW TABLES FROM orders WHERE 1=1":                     sel,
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

func TestCreateTableAutoIncrement(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{DDL: true}}
	for _, sql := range []string{
		`CREATE TABLE items (
			id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			modified_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			rating TINYINT UNSIGNED NOT NULL DEFAULT 0,
			label VARCHAR(64) COMMENT '甲;乙',
			PRIMARY KEY (id),
			CONSTRAINT chk_rating CHECK (rating <= 100),
			CONSTRAINT chk_label CHECK (label IS NULL OR CHAR_LENGTH(TRIM(label)) > 0)
		) ENGINE=InnoDB AUTO_INCREMENT=100000000 COMMENT='配置'`,
		"CREATE TABLE `orders`.`links` (id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY, a INT, b INT, UNIQUE KEY uk_a (a), KEY idx_b (b)) AUTO_INCREMENT 100000000 DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;",
	} {
		if plan, err := Authorize(sql, "STRICT_TRANS_TABLES", p); err != nil || !plan.DDL {
			t.Errorf("expected DDL plan, got %+v, %v", plan, err)
		}
	}
	const stmt = "CREATE TABLE t(id INT AUTO_INCREMENT PRIMARY KEY) AUTO_INCREMENT=100000000"
	if err := CheckRequest(stmt, p, false); err != RevisionRequired {
		t.Errorf("missing revision: %v", err)
	}
	if _, err := Authorize("CREATE TABLE outside.t(id INT PRIMARY KEY) AUTO_INCREMENT=9", "", p); err != denied {
		t.Errorf("outside scope: %v", err)
	}
	p.Allow.DDL = false
	if _, err := Authorize(stmt, "", p); err == nil || !strings.Contains(err.Error(), "DDL permission") {
		t.Errorf("missing permission: %v", err)
	}
}

func TestUnsupportedDiagnostics(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{DDL: true}}
	const table = "CREATE TABLE private_name(id INT PRIMARY KEY) "
	for _, tc := range []struct{ sql, mode, hint string }{
		{table + "ENGINE=InnoDB AUTO_INCREMENT=9 CONNECTION='private_value'", "", "CREATE TABLE option #3"},
		{table + "FORCE AUTO_INCREMENT=9", "", "FORCE AUTO_INCREMENT"},
		{"CREATE TABLE private_name(id INT STORAGE DISK) STATS_SAMPLE_PAGES=5", "", "parser warning"},
		{"CREATE TABLE private_name(id INT,)", "", "could not parse"},
		{"CREATE TABLE private_name(\nid INT,)", "", "line 2, column"},
		{"ALTER TABLE private_name ADD INDEX k(id), RENAME TO private_other", "", "operation #2"},
		{table, "INVALID_MODE", "SQL mode"},
	} {
		_, err := Authorize(tc.sql, tc.mode, p)
		r, ok := err.(*Rejection)
		if !ok || r.Code != "SQL_UNSUPPORTED" || !strings.Contains(r.Hint, tc.hint) || strings.Contains(r.Hint, "private_") {
			t.Errorf("expected %q without SQL details, got %v", tc.hint, err)
		}
	}
}

func TestTableOptions(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{DDL: true}}
	for _, prefix := range []string{"CREATE TABLE t(id INT PRIMARY KEY) ", "ALTER TABLE orders.t "} {
		for _, options := range []string{
			"ROW_FORMAT=DYNAMIC AUTO_INCREMENT=100000000 COMMENT='a;b'",
			"DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin",
			"AVG_ROW_LENGTH=1024 MAX_ROWS=100000 MIN_ROWS=100 KEY_BLOCK_SIZE=8 CHECKSUM=1",
			"COMPRESSION='zlib' PACK_KEYS=DEFAULT DELAY_KEY_WRITE=1",
			"STATS_PERSISTENT=1 STATS_AUTO_RECALC=DEFAULT STATS_SAMPLE_PAGES=5",
		} {
			if plan, err := Authorize(prefix+options, "", p); err != nil || !plan.DDL {
				t.Errorf("%s%s: %+v %v", prefix, options, plan, err)
			}
		}
		p.Allow.Delete = true
		for _, options := range []string{
			"CONNECTION='private_value'", "DATA DIRECTORY='private_value'", "INDEX DIRECTORY='private_value'",
			"TABLESPACE private_value", "ENGINE=FEDERATED", "FORCE AUTO_INCREMENT=9", "UNION=(outside.t)",
			"STATS_AUTO_RECALC=1 UNION=(outside.t)", "STATS_SAMPLE_PAGES=10 PASSWORD='private_value'",
		} {
			if _, err := Authorize(prefix+options, "", p); err == nil || strings.Contains(err.Error(), "private_value") {
				t.Errorf("%s%s: %v", prefix, options, err)
			}
		}
		p.Allow.Delete = false
	}
}

func TestScopedStatements(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{DDL: true, Select: true}}
	for _, stmt := range []string{
		"ALTER TABLE t RENAME COLUMN a TO b, RENAME INDEX x TO y",
		"ALTER TABLE t ALTER COLUMN a SET DEFAULT 1, ALTER COLUMN b DROP DEFAULT",
		"ALTER TABLE t ADD CONSTRAINT positive CHECK (a>0)",
		"ALTER TABLE t ADD INDEX idx ((LOWER(name))), ALGORITHM=INPLACE, LOCK=NONE",
		"CREATE TABLE benchmark (id INT PRIMARY KEY)",
		"ALTER TABLE t ADD INDEX sleep (id)",
		"SHOW COLUMNS FROM orders.t WHERE Field LIKE 'a%'",
		"SHOW TABLE STATUS FROM orders WHERE Name = ?",
		"SELECT UUID(), MD5('x'), SHA2('x', 256), REGEXP_REPLACE('a','a','b')",
		"SELECT LPAD(LOWER('x'),4,'0'), ROUND(LOG2(8)), JSON_DEPTH(JSON_ARRAY(1))",
		"SELECT JSON_ARRAYAGG(a), JSON_OBJECTAGG(a, b) FROM t",
		"SELECT CONVERT_TZ(NOW(), '+00:00', '+08:00'), WEEKDAY(NOW()), LAST_DAY(NOW())",
	} {
		if _, err := Authorize(stmt, "", p, make([]string, strings.Count(stmt, "?"))...); err != nil {
			t.Errorf("%s: %v", stmt, err)
		}
	}
	p.Allow.Delete = true
	for _, stmt := range []string{
		"ALTER TABLE outside.t ADD INDEX idx (id)", "ALTER TABLE t ADD INDEX idx(id), RENAME TO outside.t",
		"ALTER TABLE t ADD CONSTRAINT fk FOREIGN KEY (id) REFERENCES outside.t(id)",
		"ALTER TABLE t ADD CONSTRAINT c CHECK (outside.f(a))", "ALTER TABLE t ALTER COLUMN a SET DEFAULT (outside.f())",
		"ALTER TABLE t ADD INDEX idx ((outside.f(a)))", "ALTER TABLE t ADD COLUMN x INT AS (outside.f(id))",
		"ALTER TABLE t ADD CONSTRAINT c CHECK (SLEEP(1))", "ALTER TABLE t ALTER COLUMN a SET DEFAULT (GET_LOCK('a',1))",
		"CREATE TABLE t(id INT, CHECK (BENCHMARK(1,1)))", "CREATE INDEX idx ON t ((LOAD_FILE('x')))",
		"SHOW COLUMNS FROM outside.t WHERE Field='id'", "SHOW TABLES WHERE outside.f()",
		"SHOW TABLES WHERE EXISTS (SELECT 1 FROM outside.t)", "SHOW DATABASES WHERE 1=1",
		"SELECT outside.MD5('a')", "SELECT unknown_fn(1)", "SELECT UUID(), SLEEP(1)",
		"CREATE TABLE t (id INT) AS SELECT id FROM outside.t", "CREATE TEMPORARY TABLE t(id INT)",
		"ALTER TABLE t DISCARD TABLESPACE", "ALTER TABLE t DROP PARTITION p",
	} {
		if _, err := Authorize(stmt, "", p); err == nil {
			t.Errorf("accepted %s", stmt)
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
