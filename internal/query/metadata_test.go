package query

import (
	"strings"
	"testing"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

func TestMetadataScope(t *testing.T) {
	p := config.Policy{Database: "orders", Databases: []string{"orders", "users"}, Allow: config.Permissions{Select: true, Insert: true, Update: true, Delete: true, DDL: true}}
	const base = "SELECT * FROM information_schema.COLUMNS WHERE "
	for _, tc := range []struct {
		sql    string
		params []string
		ok     bool
	}{
		{base + "TABLE_SCHEMA = DATABASE() AND TABLE_NAME='items' ORDER BY ORDINAL_POSITION", nil, true},
		{"SELECT ?, c.COLUMN_NAME FROM INFORMATION_SCHEMA.columns c WHERE c.TABLE_NAME=? AND c.table_schema IN (?, 'users')", []string{"other", "items", "orders"}, true},
		{"SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME='users'", nil, true},
		{base + "TABLE_SCHEMA = 'orders' OR TABLE_SCHEMA = 'users'", nil, true},
		{base + "TABLE_SCHEMA = 'Orders'", nil, false},
		{base + "TABLE_SCHEMA = 'other'", nil, false},
		{base + "TABLE_SCHEMA = ? AND TABLE_NAME=?", []string{"outside", "orders"}, false},
		{base + "TABLE_SCHEMA = ?", nil, false},
		{base + "TABLE_SCHEMA IN ('orders',?)", []string{"other"}, false},
		{base + "TABLE_SCHEMA IN ('orders',0)", nil, false},
		{base + "TABLE_SCHEMA NOT IN ('users')", nil, false},
		{base + "TABLE_SCHEMA='orders' OR 1=1", nil, false},
		{base + "TABLE_SCHEMA='orders' AND EXISTS (SELECT 1 FROM users.t)", nil, false},
		{base + "TABLE_SCHEMA='orders' UNION SELECT * FROM information_schema.COLUMNS", nil, false},
		{"SELECT * FROM information_schema.TABLES t JOIN information_schema.COLUMNS c WHERE t.TABLE_SCHEMA='orders'", nil, false},
		{"SELECT * FROM information_schema.PROCESSLIST WHERE TABLE_SCHEMA='orders'", nil, false},
		{"SELECT * FROM mysql.user", nil, false},
		{"SELECT * FROM information_ſchema.COLUMNS WHERE TABLE_SCHEMA='orders'", nil, false},
		{"SELECT * FROM information_schema.VIEWS WHERE TABLE_SCHEMA='orders'", nil, true},
		{"SELECT * FROM information_schema.COLUMNS WHERE TABLE_SCHEMA LIKE 'orders%'", nil, false},
		{"SELECT * FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=CONCAT('or','ders')", nil, false},
		{"WITH c AS (SELECT * FROM information_schema.COLUMNS) SELECT * FROM c", nil, false},
		{"SELECT * FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() FOR UPDATE", nil, false},
		{"DELETE FROM information_schema.TABLES WHERE TABLE_SCHEMA='orders'", nil, false},
		{"SELECT * FROM information_schema.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA='orders'", nil, false},
		{"SELECT * FROM information_schema.KEY_COLUMN_USAGE WHERE TABLE_SCHEMA='orders' AND (REFERENCED_TABLE_SCHEMA IS NULL OR REFERENCED_TABLE_SCHEMA='users')", nil, true},
		{"SELECT * FROM information_schema.REFERENTIAL_CONSTRAINTS WHERE CONSTRAINT_SCHEMA='orders' AND UNIQUE_CONSTRAINT_SCHEMA='other'", nil, false},
		{"SELECT * FROM information_schema.REFERENTIAL_CONSTRAINTS WHERE CONSTRAINT_SCHEMA='orders' AND UNIQUE_CONSTRAINT_SCHEMA='users'", nil, true},
	} {
		_, err := Authorize(tc.sql, "", p, tc.params...)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.sql, err)
		}
	}
	if _, err := Authorize(base+"TABLE_NAME='items'", "", p); err == nil || !strings.Contains(err.Error(), "METADATA_SCOPE_REQUIRED") ||
		!strings.Contains(err.Error(), "DATABASE()") || !strings.Contains(err.Error(), "string literal") || !strings.Contains(err.Error(), "= ?") {
		t.Error(err)
	}
	if _, err := Authorize(base+"TABLE_SCHEMA = ?", "", p, "outside"); err == nil || !strings.Contains(err.Error(), "PERMISSION_DENIED") {
		t.Error("expected permission denial", err)
	}
	p.Allow.Select = false
	if _, err := Authorize(base+"TABLE_SCHEMA=DATABASE()", "", p); err == nil || !strings.Contains(err.Error(), "SELECT permission") {
		t.Error(err)
	}
}

func TestMetadataQueries(t *testing.T) {
	p := config.Policy{Database: "orders", Databases: []string{"orders"}, Allow: config.Permissions{Select: true, Insert: true}}
	const columns = "SELECT c.column_name FROM information_schema.columns c "
	const views = "information_schema.views v "
	const join = columns + "JOIN " + views + "ON c.table_name=v.table_name "
	const scope = "WHERE c.table_schema=DATABASE() "
	const exists = columns + scope + "AND EXISTS (SELECT 1 FROM " + views
	const missing = "METADATA_SCOPE_REQUIRED"
	const forbidden = "PERMISSION_DENIED"
	const shape = "SQL_UNSUPPORTED"
	for _, tc := range []struct {
		sql    string
		code   string
		params []string
	}{
		{"SELECT table_name,group_concat(column_name) FROM information_schema.columns WHERE table_schema='orders' AND table_name IN (SELECT table_name FROM information_schema.tables WHERE table_schema='orders' AND table_type='VIEW') GROUP BY table_name LIMIT 12", "", nil},
		{"SELECT view_definition,definer,security_type,is_updatable FROM " + views + "WHERE v.table_schema=?", "", []string{"orders"}},
		{join + scope + "AND v.table_schema IN (?, DATABASE())", "", []string{"orders"}},
		{join + "AND v.table_schema=? " + scope, "", []string{"orders"}},
		{columns + "LEFT JOIN " + views + "ON v.table_schema=? " + scope, "", []string{"orders"}},
		{columns + "RIGHT JOIN " + views + "ON c.table_schema=? WHERE v.table_schema=DATABASE()", "", []string{"orders"}},
		{exists + "WHERE v.table_name=c.table_name AND v.table_schema=?)", "", []string{"orders"}},
		{"SELECT (SELECT COUNT(*) FROM " + views + "WHERE v.table_schema=?) FROM information_schema.tables t WHERE t.table_schema=?", "", []string{"orders", "orders"}},
		{"SELECT * FROM (SELECT * FROM " + views + "WHERE v.table_schema=DATABASE()) d", "", nil},
		{"SELECT (SELECT COUNT(*) FROM " + views + "WHERE v.table_schema=DATABASE())", "", nil},
		{columns + scope + "AND EXISTS (SELECT 1 FROM information_schema.views c WHERE c.table_schema=DATABASE())", "", nil},
		{columns + "JOIN (SELECT * FROM " + views + "WHERE table_schema=DATABASE()) d ON d.table_name=c.table_name " + scope, "", nil},
		{columns + "WHERE c.table_schema=? AND EXISTS (SELECT 1 FROM " + views + "WHERE v.table_name=? AND v.table_schema=?)", "", []string{"orders", "items", "orders"}},
		{columns + "WHERE c.table_schema=? AND EXISTS (SELECT 1 FROM " + views + "WHERE v.table_name=? AND v.table_schema=?)", forbidden, []string{"orders", "orders", "outside"}},
		{join + scope + "AND v.table_schema=c.table_schema", missing, nil},
		{join + "WHERE table_schema=DATABASE()", missing, nil},
		{join + scope + "AND (v.table_schema=? OR 1=1)", missing, []string{"orders"}},
		{columns + "LEFT JOIN " + views + "ON c.table_schema=DATABASE() AND v.table_schema=DATABASE()", missing, nil},
		{columns + "RIGHT JOIN " + views + "ON c.table_schema=DATABASE() AND v.table_schema=DATABASE()", missing, nil},
		{exists + "WHERE c.table_schema=DATABASE())", missing, nil},
		{exists + "WHERE v.table_schema=?)", forbidden, []string{"outside"}},
		{columns + scope + "AND EXISTS (SELECT 1 FROM information_schema.views c)", missing, nil},
		{columns + "WHERE EXISTS (SELECT 1 FROM " + views + "WHERE v.table_schema=DATABASE())", missing, nil},
		{columns + "JOIN information_schema.columns b ON b.table_name=c.table_name " + scope, missing, nil},
		{columns + "JOIN information_schema.columns C ON true " + scope, shape, nil},
		{join + "WHERE v.table_schema=?", forbidden, []string{"outside"}},
		{join + scope + "AND v.table_schema=?", forbidden, []string{"outside"}},
		{exists + "WHERE v.table_schema=DATABASE() AND SLEEP(1))", forbidden, nil},
		{columns + scope + "AND EXISTS (SELECT 1 FROM information_schema.processlist)", forbidden, nil},
		{columns + scope + "AND EXISTS (SELECT 1 FROM orders.items)", shape, nil},
		{columns + scope + "AND EXISTS (SELECT 1 FROM outside.hidden)", forbidden, nil},
		{"SELECT * FROM (SELECT * FROM " + views + ") d WHERE d.table_schema=DATABASE()", missing, nil},
		{"WITH x AS (SELECT * FROM " + views + "WHERE table_schema=DATABASE()) SELECT * FROM x", shape, nil},
		{columns + scope + "UNION SELECT table_name FROM " + views + "WHERE table_schema=DATABASE()", shape, nil},
		{"INSERT INTO items " + columns + scope, forbidden, nil},
		{join + scope + "AND v.table_schema=? AND c.table_name=?", "INVALID_PARAMS", []string{"orders"}},
	} {
		for _, rules := range []config.TablePermissions{nil, {"orders": {"hidden": {}}}} {
			p.TablePermissions = rules
			plan, err := Authorize(tc.sql, "", p, tc.params...)
			if tc.code == "" {
				if err != nil || plan != Read {
					t.Errorf("%s: expected read, got %v", tc.sql, err)
				}
				continue
			}
			r, ok := err.(*Rejection)
			if !ok || r.Code != tc.code {
				t.Errorf("%s: expected %s, got %v", tc.sql, tc.code, err)
			} else if strings.HasPrefix(tc.sql, "WITH ") && !strings.Contains(r.Hint, "CTE") {
				t.Errorf("missing CTE guidance: %v", r)
			}
		}
	}
}
