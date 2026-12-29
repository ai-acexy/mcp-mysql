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
	names := []string{}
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
	Origins, Profiles    []string
}

const prefix = "MCP_MYSQL_"

var alias = regexp.MustCompile("^[a-z][a-z0-9_]{0,47}$")

func ValidProfileAlias(name string) bool {
	return name != "http" && alias.MatchString(name)
}

// 展平后的 DEFAULT_DATABASE、SSH_HOST 和 PROXY_HOST 等键可能属于两个别名。
func ProfileAliasesConflict(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	return a == b || b == a+"_default" || b == a+"_ssh" || b == a+"_proxy"
}

func ValidDatabase(s string) bool {
	switch strings.ToLower(s) {
	case "mysql", "information_schema", "performance_schema", "sys":
		return false
	}
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 64 && !strings.ContainsAny(s, "*,./\\\x00\r\n")
}

func list(s string) ([]string, error) {
	var out []string
	seen := make(map[string]struct{})
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if _, exists := seen[item]; item == "" || exists {
			return nil, errors.New("empty or duplicate list entry")
		}
		seen[item] = struct{}{}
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

type settingError struct{ key, hint string }

func (e *settingError) Error() string {
	return "invalid or conflicting variable " + e.key + ": " + e.hint
}

func (r *reader) invalid(k string) {
	if r.err == nil {
		r.err = &settingError{r.base + k, "Check the expected format and related settings."}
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
	if v != "true" && v != "false" && r.err == nil {
		r.err = &settingError{r.base + k, "Use true or false."}
	}
	return v == "true"
}
func (r *reader) number(k string, def int) int {
	s := r.get(k, strconv.Itoa(def))
	n, err := strconv.ParseUint(s, 10, 31)
	if (err != nil || n == 0) && r.err == nil {
		r.err = &settingError{r.base + k, "Supply a positive decimal integer."}
	}
	return int(n)
}
func (r *reader) duration(k, def string) time.Duration {
	d, err := time.ParseDuration(r.get(k, def))
	if (err != nil || d <= 0) && r.err == nil {
		r.err = &settingError{r.base + k, "Use a positive duration such as 5s or 1m."}
	}
	return d
}
func (r *reader) path(k string) string {
	s := r.get(k, "")
	if s != "" && !filepath.IsAbs(s) && r.err == nil {
		r.err = &settingError{r.base + k, "Use an absolute file path."}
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
		Policy: Policy{
			Databases: dbs,
			Database:  r.get("DEFAULT_DATABASE", dbs[0]),
			Allow: Permissions{
				Select: r.flag("ALLOW_SELECT", true),
				Insert: r.flag("ALLOW_INSERT", false),
				Update: r.flag("ALLOW_UPDATE", false),
				Delete: r.flag("ALLOW_DELETE", false),
				DDL:    r.flag("ALLOW_DDL", false),
			},
		},
		Description:    r.get("DESCRIPTION", name),
		Address:        net.JoinHostPort(r.get("HOST", ""), r.get("PORT", "3306")),
		User:           r.get("USER", ""),
		PasswordEnv:    r.secret("PASSWORD"),
		CAFile:         r.path("TLS_CA_FILE"),
		TLSServerName:  r.get("TLS_SERVER_NAME", ""),
		MaxRows:        r.number("MAX_ROWS", 500),
		MaxBytes:       r.number("MAX_RESULT_BYTES", 524288),
		MaxOpen:        r.number("MAX_OPEN_CONNS", 4),
		ConnectTimeout: r.duration("CONNECT_TIMEOUT", "8s"),
		QueryTimeout:   r.duration("QUERY_TIMEOUT", "15s"),
	}
	for _, limit := range []struct {
		field, max string
		exceeded   bool
	}{
		{"MAX_OPEN_CONNS", "128", p.MaxOpen > 128},
		{"MAX_ROWS", "100000", p.MaxRows > 100000},
		{"MAX_RESULT_BYTES", "33554432", p.MaxBytes > 32<<20},
		{"CONNECT_TIMEOUT", "2m", p.ConnectTimeout > 2*time.Minute},
		{"QUERY_TIMEOUT", "30m", p.QueryTimeout > 30*time.Minute},
	} {
		if limit.exceeded && r.err == nil {
			r.err = &settingError{r.base + limit.field, "Value exceeds maximum " + limit.max + "."}
		}
	}
	p.TLSEnabled = r.flag("TLS_ENABLED", p.CAFile != "" || p.TLSServerName != "")
	if !slices.Contains(dbs, p.Database) && r.err == nil {
		r.err = &settingError{r.base + "DEFAULT_DATABASE", "Select a database declared in this profile."}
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

func Read() (Config, error) {
	return read(os.Environ())
}

func read(env []string) (Config, error) {
	values := map[string]string{}
	for _, pair := range env {
		k, v, _ := strings.Cut(pair, "=")
		if k == prefix+"CONFIG_YAML" {
			return LoadYAML(v)
		}
		if strings.HasPrefix(k, prefix) {
			values[k] = v
		}
	}
	return parseSettings(values, nil)
}

func parseSettings(values map[string]string, rules map[string]TablePermissions) (Config, error) {
	r := reader{base: prefix, values: values, used: map[string]bool{}}
	transport := r.get("TRANSPORT", "stdio")
	names, err := list(r.get("PROFILES", ""))
	if err != nil || len(names) > 32 {
		return Config{}, errors.New("set MCP_MYSQL_PROFILES to 1–32 aliases")
	}
	cfg := Config{Profiles: map[string]Profile{}}
	for _, name := range names {
		if !ValidProfileAlias(name) {
			return Config{}, errors.New("invalid profile alias")
		}
		for existing := range cfg.Profiles {
			if ProfileAliasesConflict(name, existing) {
				return Config{}, errors.New("conflicting profile aliases")
			}
		}
		p := r.profile(name)
		p.TablePermissions = rules[name]
		if len(p.TablePermissions) > 0 {
			// 每个策略版本只汇总一次，避免在每条 SQL 的预检和终检遍历全部配置。
			ops := p.Operations()
			p.operationUnion = &ops
		}
		cfg.Profiles[name] = p
	}
	if r.err != nil {
		return Config{}, r.err
	}
	for _, name := range names {
		if err := validateProfile(name, cfg.Profiles[name]); err != nil {
			return Config{}, err
		}
	}
	r.base = prefix
	if transport == "http" {
		host, port := r.get("HTTP_HOST", "127.0.0.1"), r.number("HTTP_PORT", 8080)
		h := &HTTP{Address: net.JoinHostPort(host, strconv.Itoa(port)), Path: r.get("HTTP_PATH", "/mcp"), Token: r.get("HTTP_TOKEN", "")}
		if net.ParseIP(host) == nil {
			r.invalid("HTTP_HOST")
		}
		if port > 65535 || !strings.HasPrefix(h.Path, "/") || strings.ContainsAny(h.Path, "?#%\\ \t\n\r") || strings.Contains(h.Path, "..") || strings.Contains(h.Path, "//") {
			return Config{}, errors.New("invalid HTTP endpoint")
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
		h.Profiles = visible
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
		if p.Operations() == (Permissions{}) {
			delete(cfg.Profiles, name)
		}
	}
	if len(cfg.Profiles) == 0 {
		return Config{}, errors.New("no enabled profiles")
	}
	return cfg, nil
}
