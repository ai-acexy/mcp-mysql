package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Environment bool               `json:"-"`
	HTTP        *HTTP              `json:"-"`
	LogLevel    string             `json:"-"`
	Profiles    map[string]Profile `json:"profiles"`
}

type Profile struct {
	Databases                    []string      `json:"-"`
	Description                  string        `json:"-"`
	Allow                        Permissions   `json:"-"`
	ConnectTimeout, QueryTimeout time.Duration `json:"-"`
	MaxRows, MaxOpen, MaxBytes   int           `json:"-"`
	Address                      string        `json:"address"`
	Database                     string        `json:"database"`
	User                         string        `json:"user"`
	PasswordEnv                  string        `json:"passwordEnv"`
	CAFile                       string        `json:"caFile,omitempty"`
	TLSServerName                string        `json:"tlsServerName,omitempty"`
	LocalWithoutTLS              bool          `json:"localWithoutTLS,omitempty"`
	Proxy                        *Proxy        `json:"proxy,omitempty"`
	SSH                          *SSH          `json:"ssh,omitempty"`
}

type Proxy struct {
	Type        string `json:"type"`
	Address     string `json:"address"`
	User        string `json:"user,omitempty"`
	PasswordEnv string `json:"passwordEnv,omitempty"`
}

type SSH struct {
	Address          string `json:"address"`
	User             string `json:"user"`
	KnownHosts       string `json:"knownHosts"`
	KeyFile          string `json:"keyFile,omitempty"`
	KeyPassphraseEnv string `json:"keyPassphraseEnv,omitempty"`
	Agent            bool   `json:"agent,omitempty"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)

func endpoint(value string) (string, error) {
	host, port, err := net.SplitHostPort(value)
	if err != nil || host == "" || strings.ContainsAny(host, "/?#@ \r\n\t") {
		return "", errors.New("must be a host:port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("port must be 1–65535")
	}
	return host, nil
}

func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Config{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return Config{}, errors.New("invalid config file")
	}
	d := json.NewDecoder(io.LimitReader(f, (1<<20)+1))
	d.DisallowUnknownFields()
	var out Config
	if err := d.Decode(&out); err != nil {
		return Config{}, err
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("unexpected content after config JSON")
	}
	if len(out.Profiles) == 0 || len(out.Profiles) > 32 {
		return Config{}, errors.New("set 1–32 database profiles")
	}
	return validate(out, filepath.Dir(path))
}

func validate(out Config, dir string) (Config, error) {
	resolve := func(s string) string {
		if s == "" || filepath.IsAbs(s) {
			return s
		}
		return filepath.Join(dir, s)
	}
	for name, p := range out.Profiles {
		if !out.Environment {
			p.Databases = []string{p.Database}
			p.Allow.Select = true
			p.ConnectTimeout, p.QueryTimeout = 8*time.Second, 15*time.Second
			p.MaxRows, p.MaxOpen, p.MaxBytes = 500, 4, 512<<10
		}
		for _, db := range p.Databases {
			if !validDatabase(db) {
				return Config{}, fmt.Errorf("profile %s: invalid database", name)
			}
		}
		if !identifier.MatchString(name) {
			return Config{}, errors.New("invalid profile name")
		}
		host, err := endpoint(p.Address)
		if err != nil {
			return Config{}, fmt.Errorf("profile %s database address: %w", name, err)
		}
		if p.Database == "" || p.User == "" || p.PasswordEnv == "" {
			return Config{}, fmt.Errorf("profile %s needs database, user, passwordEnv", name)
		}
		if p.LocalWithoutTLS {
			ip := net.ParseIP(host)
			if p.Proxy != nil || p.SSH != nil || ip == nil || !ip.IsLoopback() {
				return Config{}, fmt.Errorf("profile %s: TLS may be disabled only for direct numeric loopback", name)
			}
		}
		if p.Proxy != nil {
			if p.Proxy.Type != "socks5" && p.Proxy.Type != "http-connect" && p.Proxy.Type != "https-connect" {
				return Config{}, fmt.Errorf("profile %s: unknown proxy type", name)
			}
			if _, err := endpoint(p.Proxy.Address); err != nil {
				return Config{}, fmt.Errorf("profile %s proxy: %w", name, err)
			}
			if (p.Proxy.User == "") != (p.Proxy.PasswordEnv == "") {
				return Config{}, fmt.Errorf("profile %s: proxy user and passwordEnv must be set together", name)
			}
			if p.Proxy.Type == "http-connect" && p.Proxy.User != "" {
				return Config{}, fmt.Errorf("profile %s: proxy authentication requires https-connect or socks5", name)
			}
		}
		if p.SSH != nil {
			s := p.SSH
			if _, err := endpoint(s.Address); err != nil {
				return Config{}, fmt.Errorf("profile %s ssh: %w", name, err)
			}
			if s.User == "" || s.KnownHosts == "" || s.Agent == (s.KeyFile != "") || (s.Agent && s.KeyPassphraseEnv != "") {
				return Config{}, fmt.Errorf("profile %s: ssh requires knownHosts, user, and exactly one of agent and keyFile", name)
			}
			s.KnownHosts, s.KeyFile = resolve(s.KnownHosts), resolve(s.KeyFile)
		}
		p.CAFile = resolve(p.CAFile)
		out.Profiles[name] = p
	}
	return out, nil
}
