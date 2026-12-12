package config

import (
	"strings"
	"testing"
)

func TestEnvironment(t *testing.T) {
	base := []string{"MCP_MYSQL_PROFILES=prod", "MCP_MYSQL_PROD_DATABASE=orders, users", "MCP_MYSQL_PROD_HOST=db.example", "MCP_MYSQL_PROD_USER=reader", "MCP_MYSQL_PROD_PASSWORD=placeholder"}
	cfg, err := read("", base)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Profiles["prod"]
	if p.Database != "orders" || len(p.Databases) != 2 || !p.Allow.Select || len(p.Allow.Names()) != 1 || cfg.HTTP != nil {
		t.Fatal("defaults")
	}
	cfg, err = read("", append(base, "MCP_MYSQL_PROD_DEFAULT_DATABASE=users", "MCP_MYSQL_PROD_ALLOW_INSERT=true", "MCP_MYSQL_TRANSPORT=http", "MCP_MYSQL_HTTP_TOKEN=placeholder", "MCP_MYSQL_HTTP_PROFILES=prod"))
	if err != nil || cfg.HTTP == nil || cfg.Profiles["prod"].Database != "users" || !cfg.Profiles["prod"].Allow.Insert {
		t.Fatal("HTTP profile", err)
	}
	for _, kv := range []string{"PROD_DEFAULT_DATABASE=outside", "PROD_ALLOW_SELECT=false", "PROD_ALLOW_UPDATE=1", "PROD_ALLOW_UPDTE=true", "PROD_ALLOW_DDL=", "PROD_PROXY_HOST=localhost", "TRANSPORT=http", "HTTP_TOKEN=placeholder", "PROD_DATABASE=mysql", "PROD_DATABASE=orders,,users", "PROD_DATABASE=*", "PROD_DATABASE=orders,orders", "PROFILES=prod,prod"} {
		if _, err := read("", append(base, "MCP_MYSQL_"+kv)); err == nil || strings.Contains(err.Error(), "placeholder") {
			t.Error(kv, err)
		}
	}
}
func TestAliasCollision(t *testing.T) {
	_, err := read("", []string{"MCP_MYSQL_PROFILES=dev,dev_ssh", "MCP_MYSQL_DEV_DATABASE=dev", "MCP_MYSQL_DEV_SSH_DATABASE=dev"})
	if err == nil || !strings.Contains(err.Error(), "conflicting") {
		t.Fatal(err)
	}
}

func TestUserDoesNotDeterminePermissions(t *testing.T) {
	for _, user := range []string{"root", "ROOT", "reader"} {
		cfg, err := read("", []string{
			"MCP_MYSQL_PROFILES=dev", "MCP_MYSQL_DEV_DATABASE=orders",
			"MCP_MYSQL_DEV_HOST=db.example", "MCP_MYSQL_DEV_USER=" + user,
			"MCP_MYSQL_DEV_PASSWORD=placeholder", "MCP_MYSQL_DEV_ALLOW_SELECT=false",
			"MCP_MYSQL_DEV_ALLOW_INSERT=true",
		})
		if err != nil {
			t.Fatal(err)
		}
		p := cfg.Profiles["dev"]
		if p.User != user || p.Allow != (Permissions{Insert: true}) {
			t.Errorf("unexpected policy for %s", user)
		}
	}
}
