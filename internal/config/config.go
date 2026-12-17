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
	foldConflicts map[string]*ValidationError
	YAMLPath      string
	HTTP          *HTTP `json:"-"`
	Profiles      map[string]Profile
}

type Profile struct {
	password                     string
	Databases                    []string
	Description                  string
	Allow                        Permissions
	TablePermissions             TablePermissions
	available                    *Permissions
	FoldTableNames               bool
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

type TablePermissions map[string]map[string]Permissions

// 仅用于连接可见性和早期拒绝。最终授权必须分别核对每个对象。
func (p Profile) Operations() Permissions {
	if p.available != nil {
		return *p.available
	}
	ops := p.Allow
	for _, tables := range p.TablePermissions {
		for _, t := range tables {
			ops.Select = ops.Select || t.Select
			ops.Insert = ops.Insert || t.Insert
			ops.Update = ops.Update || t.Update
			ops.Delete = ops.Delete || t.Delete
			ops.DDL = ops.DDL || t.DDL
		}
	}
	return ops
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
			if s.User == "" || s.Agent == (s.KeyFile != "") || (s.Agent && s.KeyPassphraseEnv != "") {
				return fmt.Errorf("profile %s: ssh requires user and exactly one of agent and keyFile", name)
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

// 仅在不区分大小写的物理会话创建索引。库名仍按声明精确匹配。
// 无法证明与服务器的非 ASCII 折叠一致时，不回退到默认权限。
func (p *Profile) FoldTables() bool {
	seen := map[string]bool{}
	for _, db := range p.Databases {
		key := strings.ToLower(db)
		if !asciiName(db) || seen[key] {
			return false
		}
		seen[key] = true
	}
	folded := TablePermissions{}
	for db, tables := range p.TablePermissions {
		folded[db] = map[string]Permissions{}
		for name, ops := range tables {
			key := strings.ToLower(name)
			if _, duplicate := folded[db][key]; duplicate || !asciiName(name) {
				return false
			}
			folded[db][key] = ops
		}
	}
	p.TablePermissions = folded
	p.FoldTableNames = true
	return true
}

func asciiName(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

func (p Profile) PermissionsFor(db, name string) Permissions {
	if p.FoldTableNames {
		if !asciiName(name) {
			return Permissions{}
		}
		name = strings.ToLower(name)
	}
	if ops, ok := p.TablePermissions[db][name]; ok {
		return ops
	}
	return p.Allow
}
