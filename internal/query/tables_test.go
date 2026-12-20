package query

import (
	"errors"
	"testing"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

func TestTablePermissions(t *testing.T) {
	all := config.Permissions{Select: true, Insert: true, Update: true, Delete: true, DDL: true}
	p := config.Policy{Database: "shop", Databases: []string{"shop", "acct"}, Allow: config.Permissions{Select: true}, TablePermissions: config.TablePermissions{
		"shop": {"orders": all, "secret": {}, "logs": {Insert: true}, "edits": {Update: true, Delete: true}, "copy": {DDL: true, Insert: true}},
		"acct": {"orders": {}, "users": {Select: true}},
	}}
	test := func(want, sql string, params ...string) {
		t.Helper()
		if err := CheckRequest(sql, p, true); err != nil {
			t.Fatalf("precheck %s: %v", sql, err)
		}
		_, err := Authorize(sql, "", p, params...)
		var rejection *Rejection
		if want == "" && err != nil || want != "" && (!errors.As(err, &rejection) || rejection.Code != want) {
			t.Errorf("%s: expected %q, got %v", sql, want, err)
		}
	}
	for _, sql := range []string{
		"SELECT * FROM future", "SELECT * FROM shop.orders o JOIN acct.users u ON u.id=o.id",
		"WITH secret AS (SELECT * FROM orders) SELECT * FROM secret",
		"WITH r AS (SELECT * FROM orders), s AS (SELECT * FROM r) SELECT * FROM s",
		"WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<4) SELECT * FROM r",
		"SELECT * FROM (SELECT * FROM orders) secret",
		"INSERT INTO logs SELECT * FROM orders", "UPDATE edits SET id=id+1 WHERE id=1", "DELETE FROM edits WHERE id=2",
		"UPDATE orders o JOIN acct.users u ON o.id=u.id SET o.id=u.id",
		"DELETE o FROM orders o JOIN products p ON o.id=p.id",
		"CREATE TABLE copy AS SELECT * FROM products", "CREATE TABLE copy LIKE orders",
		"ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY(id) REFERENCES products(id)",
		"SHOW COLUMNS FROM orders FROM shop", "SHOW CREATE TABLE orders", "DESC orders",
		"SHOW TABLES", "SHOW FULL TABLES FROM acct", "SHOW TABLE STATUS", "SHOW TABLE STATUS FROM shop",
		"EXPLAIN SELECT * FROM orders", "SELECT * FROM JSON_TABLE('[1]', '$[*]' COLUMNS(n INT PATH '$')) j",
		"INSERT INTO orders VALUES(1) ON DUPLICATE KEY UPDATE id=2", "REPLACE INTO orders VALUES(1)",
	} {
		test("", sql)
	}
	for _, sql := range []string{
		"SELECT * FROM secret", "SELECT * FROM acct.orders", "SELECT * FROM products s JOIN logs l ON TRUE",
		"WITH secret AS (SELECT * FROM secret) SELECT * FROM secret",
		"WITH secret AS (SELECT * FROM orders) SELECT * FROM shop.secret",
		"SELECT * FROM (WITH secret AS (SELECT * FROM orders) SELECT * FROM secret) d JOIN secret s",
		"SELECT * FROM orders UNION ALL SELECT * FROM secret",
		"EXPLAIN SELECT (SELECT id FROM secret) FROM orders",
		"SELECT * FROM JSON_TABLE((SELECT x FROM secret), '$[*]' COLUMNS(n INT PATH '$')) j",
		"INSERT INTO logs SELECT * FROM secret", "INSERT INTO products SELECT * FROM orders",
		"INSERT INTO logs VALUES(1) ON DUPLICATE KEY UPDATE id=2", "REPLACE INTO logs VALUES(1)",
		"UPDATE edits SET id=(SELECT id FROM secret)", "DELETE FROM edits WHERE EXISTS (SELECT 1 FROM secret)",
		"UPDATE orders o JOIN products p ON o.id=p.id SET p.id=1",
		"UPDATE orders o JOIN secret s ON TRUE SET o.id=1", "DELETE o,p FROM orders o JOIN products p ON TRUE",
		"CREATE TABLE copy AS SELECT * FROM logs", "CREATE TABLE copy LIKE logs",
		"ALTER TABLE orders ADD CONSTRAINT fk FOREIGN KEY(id) REFERENCES secret(id)",
		"DROP TABLE orders,copy", "TRUNCATE TABLE copy", "RENAME TABLE orders TO copy",
		"SHOW TABLES FROM outside", "SHOW TABLE STATUS FROM outside", "SHOW COLUMNS FROM orders FROM acct",
		"SHOW TABLES WHERE EXISTS (SELECT 1 FROM secret)", "SHOW TABLE STATUS WHERE outside.f()",
		"SHOW CREATE TABLE secret", "SHOW INDEX FROM secret", "DESC secret",
	} {
		test("PERMISSION_DENIED", sql)
	}
	test("SQL_UNSUPPORTED", "UPDATE orders o JOIN products p ON TRUE SET id=1")
	const meta = "SELECT column_name FROM information_schema.columns WHERE table_schema=? AND table_name=?"
	test("", meta, "shop", "orders")
	test("", meta, "acct", "orders")
	test("", meta, "shop", "secret")
	test("PERMISSION_DENIED", meta, "outside", "orders")
	test("METADATA_SCOPE_REQUIRED", meta+" OR 1=1", "shop", "orders")
	test("METADATA_SCOPE_REQUIRED", "SELECT * FROM information_schema.tables")
	test("", "SELECT * FROM information_schema.tables WHERE table_schema=DATABASE()")
	test("", "SELECT * FROM information_schema.columns WHERE table_schema IN (?,?)", "shop", "acct")
	test("PERMISSION_DENIED", "SELECT * FROM information_schema.columns WHERE table_schema IN (?,?)", "shop", "outside")
	p.Allow = config.Permissions{}
	test("", "SHOW TABLES")
	test("", "SELECT * FROM information_schema.tables WHERE table_schema=DATABASE()")
	test("", "SELECT * FROM orders")
	test("PERMISSION_DENIED", "SELECT * FROM products")
	test("", "INSERT INTO logs VALUES (1)")
	p.Allow = all
	if !p.FoldTables() {
		t.Fatal("fold tables")
	}
	test("PERMISSION_DENIED", "SELECT * FROM SeCrEt")
	test("PERMISSION_DENIED", "SELECT * FROM LOGS")
	test("", "INSERT INTO LOGS VALUES (1)")
}

func TestForeignKeyDatabase(t *testing.T) {
	p := config.Policy{Database: "shop", Databases: []string{"shop", "acct"}, TablePermissions: config.TablePermissions{
		"shop": {"child": {DDL: true}, "orders": {Select: true}},
		"acct": {"child": {DDL: true}, "users": {Select: true}},
	}}
	for _, tc := range []struct {
		child, parent string
		allow         bool
	}{
		{"child", "orders", true}, {"child", "users", false},
		{"acct.child", "orders", false}, {"acct.child", "users", true},
		{"acct.child", "shop.orders", true}, {"acct.child", "shop.users", false},
		{"acct.child", "outside.users", false}, {"shop.child", "acct.users", true},
	} {
		fk := "FOREIGN KEY(id) REFERENCES " + tc.parent + "(id)"
		for _, q := range []string{
			"CREATE TABLE " + tc.child + " (id INT, " + fk + ")",
			"ALTER TABLE " + tc.child + " ADD " + fk,
		} {
			_, err := Authorize(q, "", p)
			if tc.allow && err != nil || !tc.allow && err != denied {
				t.Errorf("%s: allowed=%v, got %v", q, tc.allow, err)
			}
		}
	}
	// DDL 的目标库不能改变取数查询的默认库。
	p.TablePermissions["acct"]["child"] = config.Permissions{DDL: true, Insert: true}
	if _, err := Authorize("CREATE TABLE acct.child AS SELECT * FROM orders", "", p); err != nil {
		t.Fatal(err)
	}
}

func TestTableScopeAndCase(t *testing.T) {
	allow := config.Permissions{Select: true, Update: true, Delete: true}
	base := config.Policy{Database: "shop", Databases: []string{"shop", "acct"}, TablePermissions: config.TablePermissions{
		"shop": {"Orders": allow, "ref": {Select: true}, "DUAL": {Select: true}},
		"acct": {"Orders": {}, "dual": {Select: true}},
	}}
	for _, fold := range []bool{false, true} {
		p := base
		if fold && !p.FoldTables() {
			t.Fatal("case folding failed")
		}
		check := func(q, mode string, ok bool, args ...string) {
			t.Helper()
			_, err := Authorize(q, mode, p, args...)
			var rejection *Rejection
			if (err == nil) != ok || err != nil && (!errors.As(err, &rejection) || rejection.Code != "PERMISSION_DENIED" && rejection.Code != "SQL_UNSUPPORTED") {
				t.Errorf("fold=%v, allowed=%v, %s: %v", fold, ok, q, err)
			}
		}
		for _, q := range []string{
			"SELECT 1", "SELECT 1 AS `dual`", "SELECT DATABASE()", "SELECT 1 FROM DUAL", "SELECT 1 UNION ALL SELECT 2",
			"SELECT 'dual', (SELECT 1) FROM Orders", "EXPLAIN SELECT 1",
			"WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<3) SELECT * FROM n",
			"WITH picked AS (SELECT * FROM Orders) SELECT * FROM picked",
			"SELECT (SELECT id FROM acct.`dual`)", "SELECT * FROM shop.DUAL", "SELECT * FROM shop /*x*/ . /*y*/ DUAL",
			"UPDATE Orders o JOIN ref r ON o.id=r.id SET o.id=r.id",
			"DELETE o FROM Orders o JOIN ref r ON o.id=r.id",
		} {
			check(q, "", true)
		}
		check("SELECT ?, (SELECT ?) /* dual */", "", true, "x", "y")
		for _, q := range []string{
			"SELECT * FROM orders", "SELECT * FROM `OrDeRs`", "SELECT * FROM shop.dual", "SELECT * FROM acct.DUAL", "SELECT * FROM `dual`", "SELECT 1 FROM /*x*/ (`dual`)",
			"WITH picked AS (SELECT * FROM Orders) SELECT * FROM PICKED",
			"WITH picked AS (SELECT * FROM Orders), s AS (SELECT * FROM PICKED) SELECT * FROM S",
			"WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM N WHERE x<3) SELECT * FROM N",
			"UPDATE Orders o JOIN ref r ON o.id=r.id SET O.id=r.id", "DELETE O FROM Orders o JOIN ref r ON o.id=r.id",
		} {
			check(q, "", fold)
		}
		check(`SELECT * FROM "dual"`, "ANSI_QUOTES", fold)
		for _, q := range []string{
			"SELECT (SELECT 1 FROM denied_table)", "SELECT 1 UNION ALL SELECT * FROM denied_table",
			"SELECT * FROM acct.Orders", "SELECT * FROM outside.`dual`", "SELECT * FROM ACCT.Orders",
			"WITH picked AS (SELECT * FROM Orders) SELECT * FROM shop.PICKED",
			"WITH picked AS (SELECT * FROM denied_table) SELECT * FROM PICKED",
			"WITH picked AS (SELECT * FROM PICKED) SELECT * FROM picked",
			"SELECT * FROM (WITH picked AS (SELECT 1) SELECT * FROM picked) d JOIN PICKED p ON TRUE",
			"UPDATE Orders o JOIN ref r ON o.id=r.id SET R.id=1", "DELETE R FROM Orders o JOIN ref r ON TRUE",
			"WITH src AS (SELECT * FROM Orders) UPDATE ref JOIN SRC ON TRUE SET ref.id=1",
		} {
			check(q, "", false)
		}
		check("UPDATE Orders a JOIN ref A ON TRUE SET a.id=1", "", !fold)
	}
	noRead := config.Policy{Database: "shop", Databases: []string{"shop"}, TablePermissions: config.TablePermissions{"shop": {"logs": {Insert: true}}}}
	for _, q := range []string{"SELECT 1", "WITH a AS (SELECT 1) SELECT * FROM a", "INSERT INTO logs SELECT 1"} {
		var rejection *Rejection
		if _, err := Authorize(q, "", noRead); !errors.As(err, &rejection) || rejection.Code != "PERMISSION_DENIED" {
			t.Errorf("expected missing SELECT for %s: %v", q, err)
		}
	}
}
