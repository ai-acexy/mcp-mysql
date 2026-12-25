package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mysql.yaml")
	fixtures := strings.NewReplacer(
		"/example", strconv.Quote(path+".example"),
		"/key", strconv.Quote(path+".key"),
	)
	load := func(body string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(fixtures.Replace(body)), 0600); err != nil {
			t.Fatal(err)
		}
		return read([]string{"MCP_MYSQL_CONFIG_YAML=" + path, "MCP_MYSQL_CONFIG=bad", "MCP_MYSQL_DEV_PASSWORD=ignored", "MCP_MYSQL_DEV_TLS_ENABLED=true", "MCP_MYSQL_DEV_ALLOW_UPDATE=true", "MCP_MYSQL_PROFILES=invalid", "MCP_MYSQL_UNKNOWN=1", "MCP_MYSQL_TRANSPORT=http"})
	}
	const minimal = "databases:\n  dev:\n    host: db.invalid\n    user: reader\n    password: placeholder\n    database: orders\n"
	cfg, err := load(minimal)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Profiles["dev"]
	if cfg.YAMLPath != path || cfg.HTTP != nil || p.Password() != "placeholder" || p.TLSEnabled || p.Address != "db.invalid:3306" || p.Allow != (Permissions{Select: true}) || p.MaxRows != 500 {
		t.Fatal("unexpected YAML defaults")
	}
	cfg, err = load(minimal + "  other: {host: db.invalid, user: writer, password: placeholder, database: other, tls: true, permissions: [update], limits: {maxRows: 10}}")
	if err != nil {
		t.Fatal(err)
	}
	dev, other := cfg.Profiles["dev"], cfg.Profiles["other"]
	if dev.TLSEnabled || dev.Allow != (Permissions{Select: true}) || dev.MaxRows != 500 ||
		!other.TLSEnabled || other.Allow != (Permissions{Update: true}) || other.MaxRows != 10 {
		t.Fatal("profiles must not inherit TLS, permissions or limits")
	}
	cfg, err = load(minimal + "    ssh: {host: jump.invalid, user: test, keyFile: /key}\n")
	if err != nil || cfg.Profiles["dev"].SSH == nil || cfg.Profiles["dev"].SSH.KnownHosts != "" {
		t.Fatal("expected optional knownHosts", err)
	}
	for tls, enabled := range map[string]bool{"true": true, "false": false, "{enabled: true}": true, "{caFile: /example}": true, "{serverName: db.invalid}": true} {
		got, err := load(minimal + "    tls: " + tls)
		if err != nil || got.Profiles["dev"].TLSEnabled != enabled {
			t.Errorf("tls %s: %v", tls, err)
		}
	}
	for _, extra := range []string{"logLevel: debug", "    tls: {enabled: false, caFile: /example}", "    host: db2.invalid", "    permissios: [select]", "    permissions: [unknown]", "    permissions: [select, select]", "    permissions: []", "    tls: {enabled: false, serverName: db.invalid}", "    limits: {queryTimeout: 0s}", "    proxy: {}", "    permissions: select", "---\nother: file", "    description: *missing", "    tls: null", "    description: [placeholder]"} {
		if _, err := load(minimal + extra); err == nil || strings.Contains(err.Error(), "placeholder") {
			t.Errorf("expected sanitized validation error for %s", extra)
		}
	}
	cfg, err = load(`transport: http
http:
  host: "0.0.0.0"
  token: placeholder
  profiles: [dev]
databases:
  hidden: {host: db.invalid, user: user, password: placeholder, database: hidden}
  dev:
    host: db.invalid
    user: reader
    password: placeholder
    database: [orders, users]
    defaultDatabase: users
    permissions: [update, select]
    limits: {maxRows: 50}
    tls: {serverName: db.invalid}
    proxy: {type: socks5, host: proxy.invalid, port: 1080, user: proxy, password: example}
    ssh: {host: ssh.invalid, user: user, knownHosts: /example, keyFile: /key, keyPassphrase: example}
`)
	if err != nil {
		t.Fatal(err)
	}
	p = cfg.Profiles["dev"]
	if cfg.HTTP == nil || cfg.HTTP.Address != "0.0.0.0:8080" || len(cfg.Profiles) != 1 || p.Database != "users" || p.Allow != (Permissions{Select: true, Update: true}) || p.MaxRows != 50 || !p.TLSEnabled || p.Proxy.Password() != "example" || p.SSH.Passphrase() != "example" {
		t.Error("YAML advanced settings")
	}
	for _, value := range []string{"", "relative.yaml", path + ".missing"} {
		if _, err := read([]string{"MCP_MYSQL_CONFIG_YAML=" + value}); err == nil {
			t.Error("invalid path accepted")
		}
	}
}

func TestTablePermissionYAML(t *testing.T) {
	file := filepath.Join(t.TempDir(), "profile.yaml")
	load := func(dbs, groups string) (Profile, error) {
		t.Helper()
		body := "databases:\n  p:\n    host: db.invalid\n    user: reader\n    password: placeholder\n    database: " + dbs + "\n" + groups
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadYAML(file)
		return cfg.Profiles["p"], err
	}
	const head = "    tablePermissions:\n"
	p, err := load("a", head+"      - permissions: [update]\n        tables: [a1,a2]\n      - permissions: []\n        tables: [secret]\n")
	if err != nil || p.PermissionsFor("a", "a1") != (Permissions{Update: true}) || p.PermissionsFor("a", "a2").Select || !p.PermissionsFor("a", "new").Select || p.PermissionsFor("a", "secret") != (Permissions{}) {
		t.Fatal("default/override mismatch", err)
	}
	p, err = load("[a,b]", "    permissions: []\n"+head+"      - permissions: [insert]\n        tables: {a: [items], b: [items]}\n")
	if err != nil || p.Allow != (Permissions{}) || !p.PermissionsFor("b", "items").Insert || p.PermissionsFor("a", "other").Insert {
		t.Fatal("allowlist mismatch", err)
	}
	for suffix, want := range map[string]string{
		"{permissions: [update], tables: [x]}":              "TABLE_DATABASE_REQUIRED",
		"{permissions: [select], tables: {b: [x,x]}}":       "DUPLICATE_TABLE_PERMISSION",
		"{permissions: [select], tables: {b: [x], b: [y]}}": "DUPLICATE_FIELD",
		"{tables: {b: [x]}}":                                "MISSING_FIELD",
		"{permissions: [select], tables: {a: []}}":          "EMPTY_TABLE_LIST",
		"{permissions: [select], tables: {a: ['*']}}":       "INVALID_TABLE_NAME",
		"{permissions: [select], tables: {outside: [x]}}":   "TABLE_DATABASE_NOT_ALLOWED",
		"{permissions: [select,SELECT], tables: {a: [x]}}":  "DUPLICATE_PERMISSION",
		"{permissions: [select], other: [x]}":               "UNKNOWN_FIELD",
	} {
		_, err = load("[a,b]", head+"      - "+suffix)
		e, ok := err.(*ValidationError)
		if !ok || e.Issues[0].Code != want || e.Issues[0].Line != 8 || e.Issues[0].Column == 0 || !strings.HasPrefix(e.Issues[0].Path, "databases.p.tablePermissions[0]") {
			t.Errorf("%s: %v", want, err)
		}
	}
	for _, field := range []string{"defaultDatabase: other", "tls: enabled", "limits: {queryTimeout: tomorrow}"} {
		_, err = load("a", "    "+field+"\n")
		problem, ok := err.(*ValidationError)
		if !ok || problem.Issues[0].Line != 7 || problem.Issues[0].Hint == "" || !strings.HasPrefix(problem.Issues[0].Path, "databases.p.") {
			t.Fatalf("missing setting location: %v", err)
		}
	}
	p, err = load("a", head+"      - {permissions: [select], tables: [Orders, orders]}\n")
	if err != nil || p.FoldTables() {
		t.Fatal("case collision must fail on folded server")
	}
	_, err = load("a", head+strings.Repeat("      - {permissions: [bad], tables: [x]}\n", 30))
	e, ok := err.(*ValidationError)
	if !ok || !e.Truncated || len(e.Issues) != 20 || e.Issues[2].RelatedLine != 8 {
		t.Fatal("bounded multi-error report", err)
	}
}

func TestConnectionIssueLocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.yaml")
	const base = "databases:\n  dev:\n    host: db.invalid\n    user: reader\n    password: placeholder\n    database: shop\n    "
	for _, tc := range []struct{ setting, field string }{
		{"port: 65536", "port"},
		{"tls: {enabled: false, serverName: db.invalid}", "tls.enabled"},
		{"proxy: {type: invalid}", "proxy.type"},
		{"proxy: {type: socks5, host: proxy.invalid}", "proxy"},
		{"proxy: {type: socks5, host: proxy.invalid, port: 0}", "proxy.port"},
		{"ssh: {host: jump.invalid, user: u, agent: true, keyPassphrase: placeholder}", "ssh.keyPassphrase"},
	} {
		if err := os.WriteFile(path, []byte(base+tc.setting+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadYAML(path)
		e, ok := err.(*ValidationError)
		if !ok || len(e.Issues) != 1 || strings.Contains(err.Error(), "placeholder") {
			t.Fatal("invalid connection diagnostic")
		}
		i := e.Issues[0]
		if i.Profile != "dev" || i.Path != "databases.dev."+tc.field || i.Line != 7 || i.Column == 0 {
			t.Errorf("expected %s on line 7, got %v", tc.field, i)
		}
	}
}

func TestTableNameDiagnostics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "names.yaml")
	load := func(dbs, rules string) Config {
		t.Helper()
		body := "databases:\n  p:\n    host: db.invalid\n    user: reader\n    password: placeholder\n    database: " + dbs + "\n    tablePermissions: " + rules + "\n"
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadYAML(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	const single = "[{permissions: [select], tables: {a: [Orders]}}]"
	for _, tc := range []struct {
		dbs, rules, path string
		related          int
	}{
		{"[a, A]", single, "database[1]", 6},
		{"'a,A'", single, "database", 6},
		{"[a, 销售]", single, "database[1]", 0},
		{"a", "[{permissions: [], tables: [订单]}]", "tablePermissions[0].tables[0]", 0},
		{"a", "[{permissions: [], tables: [Orders,orders]}]", "tablePermissions[0].tables[1]", 7},
		{"[a,b]", "[{permissions: [], tables: {a: [Orders], b: [orders]}}]", "", 0},
		{"[a,A]", "[]", "", 0},
	} {
		cfg := load(tc.dbs, tc.rules)
		p := cfg.Profiles["p"]
		problems := cfg.FoldConflicts("p")
		if tc.path == "" {
			if problems != nil || len(p.TablePermissions) > 0 && !p.FoldTables() {
				t.Fatal("unexpected conflict", problems)
			}
			continue
		}
		if problems == nil || len(problems.Issues) != 1 || p.FoldTables() {
			t.Fatalf("mode checks disagree for %s", tc.path)
		}
		i := problems.Issues[0]
		if i.Path != "databases.p."+tc.path || i.Code != "TABLE_NAME_CONFLICT" || i.RelatedLine != tc.related || i.Profile != "p" || i.Line == 0 || i.Column == 0 {
			t.Fatal("bad location", i)
		}
	}
	var all ValidationError
	one := load("[a,A]", single).FoldConflicts("p")
	for range 21 {
		all.Merge(one)
	}
	if len(all.Issues) != 20 || !all.Truncated {
		t.Fatal("merged errors not bounded")
	}
}
