package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Permissions struct{ Select, Insert, Update, Delete, DDL bool }

func (p Permissions) Names() []string {
	var names []string
	for _, op := range []struct {
		name string
		on   bool
	}{{"SELECT", p.Select}, {"INSERT", p.Insert}, {"UPDATE", p.Update}, {"DELETE", p.Delete}, {"DDL", p.DDL}} {
		if op.on {
			names = append(names, op.name)
		}
	}
	return names
}

type HTTP struct {
	Address, Path, Token string
	Origins              []string
}

const prefix = "MCP_MYSQL_"

var alias = regexp.MustCompile("^[a-z][a-z0-9_]{0,47}$")

func validDatabase(s string) bool {
	switch strings.ToLower(s) {
	case "mysql", "information_schema", "performance_schema", "sys":
		return false
	}
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 64 && !strings.ContainsAny(s, "*,./\\\x00\r\n")
}

func list(s string) ([]string, error) {
	var out []string
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" || slices.Contains(out, item) {
			return nil, errors.New("empty or duplicate list entry")
		}
		out = append(out, item)
	}
	return out, nil
}

type reader struct {
	values map[string]string
	used   map[string]bool
	base   string
	err    error
}

func (r *reader) invalid(k string) {
	if r.err == nil {
		r.err = fmt.Errorf("invalid or conflicting variable %s%s", r.base, k)
	}
}
func (r *reader) get(k, def string) string {
	name := r.base + k
	if r.used[name] {
		r.invalid(k)
	}
	r.used[name] = true
	v, ok := r.values[name]
	if !ok {
		return def
	}
	if v == "" {
		r.invalid(k)
	}
	return v
}
func (r *reader) secret(k string) string {
	if r.get(k, "") == "" {
		return ""
	}
	return r.base + k
}
func (r *reader) flag(k string, def bool) bool {
	v := r.get(k, strconv.FormatBool(def))
	if v != "true" && v != "false" {
		r.invalid(k)
	}
	return v == "true"
}
func (r *reader) number(k string, def int) int {
	s := r.get(k, strconv.Itoa(def))
	n, err := strconv.ParseUint(s, 10, 31)
	if err != nil || n == 0 {
		r.invalid(k)
	}
	return int(n)
}
func (r *reader) duration(k, def string) time.Duration {
	d, err := time.ParseDuration(r.get(k, def))
	if err != nil || d <= 0 {
		r.invalid(k)
	}
	return d
}
func (r *reader) path(k string) string {
	s := r.get(k, "")
	if s != "" && !filepath.IsAbs(s) {
		r.invalid(k)
	}
	return s
}
func (r *reader) profile(name string) Profile {
	r.base = prefix + strings.ToUpper(name) + "_"
	dbs, err := list(r.get("DATABASE", ""))
	if err != nil {
		r.invalid("DATABASE")
		return Profile{}
	}
	p := Profile{
		Databases:       dbs,
		Database:        r.get("DEFAULT_DATABASE", dbs[0]),
		Description:     r.get("DESCRIPTION", name),
		Address:         net.JoinHostPort(r.get("HOST", ""), r.get("PORT", "3306")),
		User:            r.get("USER", ""),
		PasswordEnv:     r.secret("PASSWORD"),
		CAFile:          r.path("TLS_CA_FILE"),
		TLSServerName:   r.get("TLS_SERVER_NAME", ""),
		LocalWithoutTLS: r.flag("LOCAL_WITHOUT_TLS", false),
		MaxRows:         r.number("MAX_ROWS", 500),
		MaxBytes:        r.number("MAX_RESULT_BYTES", 524288),
		MaxOpen:         r.number("MAX_OPEN_CONNS", 4),
		ConnectTimeout:  r.duration("CONNECT_TIMEOUT", "8s"),
		QueryTimeout:    r.duration("QUERY_TIMEOUT", "15s"),
		Allow: Permissions{
			Select: r.flag("ALLOW_SELECT", true),
			Insert: r.flag("ALLOW_INSERT", false),
			Update: r.flag("ALLOW_UPDATE", false),
			Delete: r.flag("ALLOW_DELETE", false),
			DDL:    r.flag("ALLOW_DDL", false),
		},
	}
	if !slices.Contains(dbs, p.Database) {
		r.invalid("DEFAULT_DATABASE")
	}
	if p.LocalWithoutTLS && (p.CAFile != "" || p.TLSServerName != "") {
		r.invalid("LOCAL_WITHOUT_TLS")
	}
	pr := Proxy{Type: r.get("PROXY_TYPE", ""), User: r.get("PROXY_USER", ""), PasswordEnv: r.secret("PROXY_PASSWORD")}
	h, port := r.get("PROXY_HOST", ""), r.get("PROXY_PORT", "")
	if h+port+pr.Type+pr.User+pr.PasswordEnv != "" {
		pr.Address = net.JoinHostPort(h, port)
		p.Proxy = &pr
	}
	ssh := SSH{User: r.get("SSH_USER", ""), Agent: r.flag("SSH_AGENT", false), KeyFile: r.path("SSH_KEY_FILE"), KnownHosts: r.path("SSH_KNOWN_HOSTS"), KeyPassphraseEnv: r.secret("SSH_KEY_PASSPHRASE")}
	h, port = r.get("SSH_HOST", ""), r.get("SSH_PORT", "")
	if h+port+ssh.User+ssh.KeyFile+ssh.KnownHosts+ssh.KeyPassphraseEnv != "" || ssh.Agent {
		if port == "" {
			port = "22"
		}
		ssh.Address = net.JoinHostPort(h, port)
		p.SSH = &ssh
	}
	return p
}

func Read(path string) (Config, error) {
	return read(path, os.Environ())
}
func read(path string, env []string) (Config, error) {
	r := reader{base: prefix, values: map[string]string{}, used: map[string]bool{}}
	for _, pair := range env {
		k, v, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(k, prefix) {
			r.values[k] = v
		}
	}
	if file := r.path("CONFIG"); file != "" {
		if path != "" {
			return Config{}, errors.New("choose one config path")
		}
		path = file
	}
	transport, level := r.get("TRANSPORT", "stdio"), r.get("LOG_LEVEL", "info")
	if !slices.Contains([]string{"error", "warn", "info", "debug"}, level) {
		r.invalid("LOG_LEVEL")
	}
	var cfg Config
	var err error
	if path != "" {
		cfg, err = Load(path)
		if err != nil {
			return Config{}, err
		}
		if _, ok := r.values[prefix+"PROFILES"]; ok {
			return Config{}, errors.New("mixed configuration sources")
		}
		for _, p := range cfg.Profiles {
			secrets := []string{p.PasswordEnv}
			if p.Proxy != nil {
				secrets = append(secrets, p.Proxy.PasswordEnv)
			}
			if p.SSH != nil {
				secrets = append(secrets, p.SSH.KeyPassphraseEnv)
			}
			for _, k := range secrets {
				if slices.Contains([]string{"MCP_MYSQL_TRANSPORT", "MCP_MYSQL_CONFIG", "MCP_MYSQL_LOG_LEVEL", "MCP_MYSQL_PROFILES"}, k) || strings.HasPrefix(k, "MCP_MYSQL_HTTP_") {
					return Config{}, errors.New("reserved credential variable")
				}
				r.used[k] = true
			}
		}
	} else {
		names, e := list(r.get("PROFILES", ""))
		if e != nil || len(names) > 32 {
			return Config{}, errors.New("set MCP_MYSQL_PROFILES to 1–32 aliases")
		}
		cfg = Config{Environment: true, Profiles: map[string]Profile{}}
		for _, name := range names {
			if name == "http" || !alias.MatchString(name) {
				return Config{}, errors.New("invalid profile alias")
			}
			cfg.Profiles[name] = r.profile(name)
		}
		if r.err != nil {
			return Config{}, r.err
		}
		cfg, err = validate(cfg, "")
		if err != nil {
			return Config{}, err
		}
	}
	cfg.LogLevel = level
	r.base = prefix
	if transport == "http" {
		host, port := r.get("HTTP_HOST", "127.0.0.1"), r.number("HTTP_PORT", 8080)
		h := &HTTP{Address: net.JoinHostPort(host, strconv.Itoa(port)), Path: r.get("HTTP_PATH", "/mcp"), Token: r.get("HTTP_TOKEN", "")}
		if !net.ParseIP(host).IsLoopback() || port > 65535 || !strings.HasPrefix(h.Path, "/") || strings.ContainsAny(h.Path, "?#%\\ \t\n\r") || strings.Contains(h.Path, "..") || strings.Contains(h.Path, "//") {
			return Config{}, errors.New("invalid HTTP loopback endpoint")
		}
		if h.Token == "" || strings.ContainsAny(h.Token, " \t\n\r") {
			r.invalid("HTTP_TOKEN")
		}
		if origins := r.get("HTTP_ALLOWED_ORIGINS", ""); origins != "" {
			h.Origins, err = list(origins)
			if err != nil {
				return Config{}, err
			}
			for _, o := range h.Origins {
				u, e := url.Parse(o)
				if e != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" || o != u.Scheme+"://"+u.Host || strings.Contains(o, "*") {
					r.invalid("HTTP_ALLOWED_ORIGINS")
				}
			}
		}
		visible, e := list(r.get("HTTP_PROFILES", ""))
		if e != nil {
			return Config{}, errors.New("set MCP_MYSQL_HTTP_PROFILES")
		}
		for _, name := range visible {
			if _, ok := cfg.Profiles[name]; !ok {
				r.invalid("HTTP_PROFILES")
			}
		}
		for name := range cfg.Profiles {
			if !slices.Contains(visible, name) {
				delete(cfg.Profiles, name)
			}
		}
		cfg.HTTP = h
	} else if transport != "stdio" {
		r.invalid("TRANSPORT")
	}
	if r.err != nil {
		return Config{}, r.err
	}
	for key := range r.values {
		if !r.used[key] {
			return Config{}, fmt.Errorf("unexpected variable %s", key)
		}
	}
	for name, p := range cfg.Profiles {
		if len(p.Allow.Names()) == 0 {
			delete(cfg.Profiles, name)
		}
	}
	if len(cfg.Profiles) == 0 {
		return Config{}, errors.New("no enabled profiles")
	}
	return cfg, nil
}
