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
	if cfg.HTTP == nil || len(cfg.Profiles) != 1 || p.Database != "users" || p.Allow != (Permissions{Select: true, Update: true}) || p.MaxRows != 50 || !p.TLSEnabled || p.Proxy.Password() != "example" || p.SSH.Passphrase() != "example" {
		t.Error("YAML advanced settings")
	}
	for _, value := range []string{"", "relative.yaml", path + ".missing"} {
		if _, err := read([]string{"MCP_MYSQL_CONFIG_YAML=" + value}); err == nil {
			t.Error("invalid path accepted")
		}
	}
}
