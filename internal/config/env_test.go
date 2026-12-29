package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestListOrderAndDuplicates(t *testing.T) {
	items, err := list("z, A, a")
	if err != nil || len(items) != 3 || items[0] != "z" || items[1] != "A" || items[2] != "a" {
		t.Fatal(items, err)
	}
	if _, err := list("one,two, one "); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestEnvironment(t *testing.T) {
	base := []string{"MCP_MYSQL_PROFILES=prod", "MCP_MYSQL_PROD_DATABASE=orders, users", "MCP_MYSQL_PROD_HOST=db.example", "MCP_MYSQL_PROD_USER=reader", "MCP_MYSQL_PROD_PASSWORD=placeholder"}
	cfg, err := read(base)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Profiles["prod"]
	if p.Database != "orders" || len(p.Databases) != 2 || !p.Allow.Select || len(p.Allow.Names()) != 1 || cfg.HTTP != nil {
		t.Fatal("defaults")
	}
	cfg, err = read(append(base, "MCP_MYSQL_PROD_DEFAULT_DATABASE=users", "MCP_MYSQL_PROD_ALLOW_INSERT=true", "MCP_MYSQL_TRANSPORT=http", "MCP_MYSQL_HTTP_TOKEN=placeholder", "MCP_MYSQL_HTTP_PROFILES=prod"))
	if err != nil || cfg.HTTP == nil || cfg.HTTP.Address != "127.0.0.1:8080" || cfg.Profiles["prod"].Database != "users" || !cfg.Profiles["prod"].Allow.Insert {
		t.Fatal("HTTP profile", err)
	}
	for _, kv := range []string{"CONFIG=/ignored.json", "PROD_DEFAULT_DATABASE=outside", "PROD_ALLOW_SELECT=false", "PROD_ALLOW_UPDATE=1", "PROD_ALLOW_UPDTE=true", "PROD_ALLOW_DDL=", "PROD_PROXY_HOST=localhost", "TRANSPORT=http", "HTTP_TOKEN=placeholder", "PROD_DATABASE=mysql", "PROD_DATABASE=orders,,users", "PROD_DATABASE=*", "PROD_DATABASE=orders,orders", "PROFILES=prod,prod"} {
		if _, err := read(append(base, "MCP_MYSQL_"+kv)); err == nil || strings.Contains(err.Error(), "placeholder") {
			t.Error(kv, err)
		}
	}
}

func TestHTTPHost(t *testing.T) {
	base := []string{
		"MCP_MYSQL_PROFILES=dev", "MCP_MYSQL_DEV_DATABASE=orders", "MCP_MYSQL_DEV_HOST=db.invalid",
		"MCP_MYSQL_DEV_USER=reader", "MCP_MYSQL_DEV_PASSWORD=placeholder", "MCP_MYSQL_TRANSPORT=http",
		"MCP_MYSQL_HTTP_TOKEN=placeholder", "MCP_MYSQL_HTTP_PROFILES=dev",
	}
	for host, want := range map[string]string{
		"192.168.1.10": "192.168.1.10:8080", "203.0.113.1": "203.0.113.1:8080",
		"0.0.0.0": "0.0.0.0:8080", "::": "[::]:8080", "::1": "[::1]:8080",
		"2001:db8::1": "[2001:db8::1]:8080",
	} {
		cfg, err := read(append(base, "MCP_MYSQL_HTTP_HOST="+host))
		if err != nil || cfg.HTTP == nil || cfg.HTTP.Address != want {
			t.Errorf("host %q: expected %s, error %v", host, want, err)
		}
	}
	for _, host := range []string{"", "localhost", "db.invalid", "192.168.0.1:80", "999.0.0.1", "*"} {
		if _, err := read(append(base, "MCP_MYSQL_HTTP_HOST="+host)); err == nil {
			t.Errorf("accepted invalid host %q", host)
		}
	}
}

func TestAliasCollision(t *testing.T) {
	for _, suffix := range []string{"_ssh", "_proxy", "_default"} {
		for _, names := range []string{"dev,dev" + suffix, "dev" + suffix + ",dev"} {
			_, err := read([]string{"MCP_MYSQL_PROFILES=" + names, "MCP_MYSQL_DEV_DATABASE=dev", "MCP_MYSQL_DEV" + strings.ToUpper(suffix) + "_DATABASE=dev"})
			if err == nil || !strings.Contains(err.Error(), "conflicting") {
				t.Fatal(names, err)
			}
		}
	}
}

func TestUserDoesNotDeterminePermissions(t *testing.T) {
	for _, user := range []string{"root", "ROOT", "reader"} {
		cfg, err := read([]string{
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

func TestOptionalKnownHosts(t *testing.T) {
	base := []string{"MCP_MYSQL_PROFILES=dev", "MCP_MYSQL_DEV_HOST=db.invalid", "MCP_MYSQL_DEV_DATABASE=orders", "MCP_MYSQL_DEV_USER=reader", "MCP_MYSQL_DEV_PASSWORD=placeholder", "MCP_MYSQL_DEV_SSH_HOST=jump.invalid", "MCP_MYSQL_DEV_SSH_USER=test", "MCP_MYSQL_DEV_SSH_AGENT=true"}
	for _, path := range []string{"", filepath.Join(t.TempDir(), "hosts")} {
		env := base
		if path != "" {
			env = append(base, "MCP_MYSQL_DEV_SSH_KNOWN_HOSTS="+path)
		}
		cfg, err := read(env)
		if err != nil || cfg.Profiles["dev"].SSH == nil || cfg.Profiles["dev"].SSH.KnownHosts != path {
			t.Fatal("unexpected host verification settings", err)
		}
	}
	for _, path := range []string{"", "relative"} {
		if _, err := read(append(base, "MCP_MYSQL_DEV_SSH_KNOWN_HOSTS="+path)); err == nil {
			t.Error("accepted invalid explicit path")
		}
	}
}

func TestTLSConfig(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "example")
	base := []string{"MCP_MYSQL_PROFILES=dev", "MCP_MYSQL_DEV_HOST=db.example", "MCP_MYSQL_DEV_DATABASE=orders", "MCP_MYSQL_DEV_USER=reader", "MCP_MYSQL_DEV_PASSWORD=placeholder"}
	proxy := []string{"PROXY_TYPE=socks5", "PROXY_HOST=proxy.example", "PROXY_PORT=1080"}
	ssh := []string{"SSH_HOST=ssh.example", "SSH_USER=test", "SSH_AGENT=true"}
	for _, route := range [][]string{nil, proxy, ssh, append(proxy, ssh...)} {
		for _, tc := range []struct {
			settings         string
			enabled, invalid bool
		}{
			{"", false, false}, {"TLS_ENABLED=false", false, false}, {"TLS_ENABLED=true", true, false},
			{"TLS_CA_FILE=/example", true, false}, {"TLS_SERVER_NAME=db.example", true, false},
			{"TLS_ENABLED=false TLS_CA_FILE=/example", false, true},
			{"TLS_ENABLED=false TLS_SERVER_NAME=db.example", false, true},
			{"TLS_ENABLED=1", false, true},
		} {
			env := base
			for _, kv := range append(strings.Fields(tc.settings), route...) {
				env = append(env, "MCP_MYSQL_DEV_"+strings.ReplaceAll(kv, "/example", fixture))
			}
			cfg, err := read(env)
			if (err != nil) != tc.invalid || err == nil && cfg.Profiles["dev"].TLSEnabled != tc.enabled {
				t.Errorf("%v %s: %v", route, tc.settings, err)
			}
		}
	}
	base[1] = "MCP_MYSQL_DEV_HOST=127.0.0.1"
	for _, key := range []string{"MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS=false", "MCP_MYSQL_DEV_LOCAL_WITHOUT_TLS=true", "MCP_MYSQL_LOG_LEVEL=info"} {
		if _, err := read(append(base, key)); err == nil || !strings.Contains(err.Error(), "unexpected variable") {
			t.Errorf("expected unknown setting rejection for %s: %v", key, err)
		}
	}
}

func TestResourceCeilings(t *testing.T) {
	base := []string{"MCP_MYSQL_PROFILES=dev", "MCP_MYSQL_DEV_HOST=localhost", "MCP_MYSQL_DEV_DATABASE=d", "MCP_MYSQL_DEV_USER=u", "MCP_MYSQL_DEV_PASSWORD=placeholder"}
	for _, tc := range []struct{ key, max, over string }{
		{"MAX_OPEN_CONNS", "128", "129"}, {"MAX_ROWS", "100000", "100001"}, {"MAX_RESULT_BYTES", "33554432", "33554433"}, {"CONNECT_TIMEOUT", "2m", "121s"}, {"QUERY_TIMEOUT", "30m", "1801s"},
	} {
		key := "MCP_MYSQL_DEV_" + tc.key + "="
		if _, err := read(append(base, key+tc.max)); err != nil {
			t.Fatal(tc.key, err)
		}
		if _, err := read(append(base, key+tc.over)); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Fatal("accepted", tc.key)
		}
	}
}
