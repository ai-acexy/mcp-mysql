package query

import (
	"github.com/ai-acexy/mcp-mysql/internal/config"
	"strings"
	"testing"
)

func TestMetadataScope(t *testing.T) {
	p := config.Profile{Database: "orders", Databases: []string{"orders", "users"}, Allow: config.Permissions{Select: true, Insert: true, Update: true, Delete: true, DDL: true}}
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
		{"SELECT * FROM information_schema.VIEWS WHERE TABLE_SCHEMA='orders'", nil, false},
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
		plan, err := Authorize(tc.sql, "", p, tc.params...)
		if (err == nil) != tc.ok || err == nil && len(plan.Tables) != 0 {
			t.Errorf("%s: %v", tc.sql, err)
		}
	}
	if _, err := Authorize(base+"TABLE_NAME='items'", "", p); err == nil || !strings.Contains(err.Error(), "METADATA_SCOPE_REQUIRED") {
		t.Error(err)
	}
	if _, err := Authorize(base+"TABLE_SCHEMA = ?", "", p, "outside"); err != denied {
		t.Error("expected permission denial", err)
	}
	p.Allow.Select = false
	if _, err := Authorize(base+"TABLE_SCHEMA=DATABASE()", "", p); err == nil || !strings.Contains(err.Error(), "SELECT permission") {
		t.Error(err)
	}
}
