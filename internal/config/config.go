package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	YAMLPath string
	HTTP     *HTTP `json:"-"`
	Profiles map[string]Profile
}

type Profile struct {
	password                     string
	Databases                    []string
	Description                  string
	Allow                        Permissions
	ConnectTimeout, QueryTimeout time.Duration
	MaxRows, MaxOpen, MaxBytes   int
	Address                      string
	Database                     string
	User                         string
	PasswordEnv                  string
	CAFile                       string
	TLSServerName                string
	TLSEnabled                   bool
	Proxy                        *Proxy
	SSH                          *SSH
}

type Proxy struct {
	password    string
	Type        string
	Address     string
	User        string
	PasswordEnv string
}

type SSH struct {
	passphrase       string
	Address          string
	User             string
	KnownHosts       string
	KeyFile          string
	KeyPassphraseEnv string
	Agent            bool
}

func validateEndpoint(value string) error {
	host, port, err := net.SplitHostPort(value)
	if err != nil || host == "" || strings.ContainsAny(host, "/?#@ \r\n\t") {
		return errors.New("must be a host:port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("port must be 1–65535")
	}
	return nil
}

func validate(profiles map[string]Profile) error {
	for name, p := range profiles {
		for _, db := range p.Databases {
			if !validDatabase(db) {
				return fmt.Errorf("profile %s: invalid database", name)
			}
		}
		if err := validateEndpoint(p.Address); err != nil {
			return fmt.Errorf("profile %s database address: %w", name, err)
		}
		if p.Database == "" || p.User == "" || p.PasswordEnv == "" {
			return fmt.Errorf("profile %s needs database, user, password", name)
		}
		if !p.TLSEnabled && (p.CAFile != "" || p.TLSServerName != "") {
			return fmt.Errorf("profile %s: TLS settings conflict with disabled TLS", name)
		}
		if p.Proxy != nil {
			if p.Proxy.Type != "socks5" && p.Proxy.Type != "http-connect" && p.Proxy.Type != "https-connect" {
				return fmt.Errorf("profile %s: unknown proxy type", name)
			}
			if err := validateEndpoint(p.Proxy.Address); err != nil {
				return fmt.Errorf("profile %s proxy: %w", name, err)
			}
			if (p.Proxy.User == "") != (p.Proxy.PasswordEnv == "") {
				return fmt.Errorf("profile %s: proxy user and password must be set together", name)
			}
			if p.Proxy.Type == "http-connect" && p.Proxy.User != "" {
				return fmt.Errorf("profile %s: proxy authentication requires https-connect or socks5", name)
			}
		}
		if p.SSH != nil {
			s := p.SSH
			if err := validateEndpoint(s.Address); err != nil {
				return fmt.Errorf("profile %s ssh: %w", name, err)
			}
			if s.User == "" || s.KnownHosts == "" || s.Agent == (s.KeyFile != "") || (s.Agent && s.KeyPassphraseEnv != "") {
				return fmt.Errorf("profile %s: ssh requires knownHosts, user, and exactly one of agent and keyFile", name)
			}
		}
	}
	return nil
}

func (p Profile) Password() string {
	if p.password != "" {
		return p.password
	}
	return os.Getenv(p.PasswordEnv)
}
func (p Proxy) Password() string {
	if p.password != "" {
		return p.password
	}
	return os.Getenv(p.PasswordEnv)
}
func (s SSH) Passphrase() string {
	if s.passphrase != "" {
		return s.passphrase
	}
	return os.Getenv(s.KeyPassphraseEnv)
}
