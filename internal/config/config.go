package config

import (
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

// Policy 只包含授权所需的信息，SQL 分析不接触连接凭据和网络配置。
type Policy struct {
	Database         string
	Databases        []string
	Allow            Permissions
	TablePermissions TablePermissions
	FoldTableNames   bool
	operationUnion   *Permissions
}

type Profile struct {
	Policy
	password                     string
	Description                  string
	ConnectTimeout, QueryTimeout time.Duration
	MaxRows, MaxOpen, MaxBytes   int
	Address                      string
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
func (p Policy) Operations() Permissions {
	if p.operationUnion != nil {
		return *p.operationUnion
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

func validateEndpoint(base, value string) error {
	host, port, err := net.SplitHostPort(value)
	if err != nil || host == "" || strings.ContainsAny(host, "/?#@ \r\n\t") {
		return &settingError{base + "HOST", "Supply a valid host name or IP address."}
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return &settingError{base + "PORT", "Supply a decimal port from 1 to 65535."}
	}
	return nil
}

func validateProfile(name string, p Profile) error {
	base := prefix + strings.ToUpper(name) + "_"
	for _, db := range p.Databases {
		if !validDatabase(db) {
			return &settingError{base + "DATABASE", "Use non-system database names without wildcards."}
		}
	}
	if err := validateEndpoint(base, p.Address); err != nil {
		return err
	}
	if p.User == "" {
		return &settingError{base + "USER", "Supply the database user."}
	}
	if p.PasswordEnv == "" {
		return &settingError{base + "PASSWORD", "Supply the database password."}
	}
	if !p.TLSEnabled && (p.CAFile != "" || p.TLSServerName != "") {
		return &settingError{base + "TLS_ENABLED", "Enable TLS when specifying a CA file or server name."}
	}
	if pr := p.Proxy; pr != nil {
		if pr.Type != "socks5" && pr.Type != "http-connect" && pr.Type != "https-connect" {
			return &settingError{base + "PROXY_TYPE", "Use socks5, http-connect or https-connect."}
		}
		if err := validateEndpoint(base+"PROXY_", pr.Address); err != nil {
			return err
		}
		if pr.User == "" && pr.PasswordEnv != "" {
			return &settingError{base + "PROXY_PASSWORD", "Set both proxy user and password."}
		}
		if pr.User != "" && pr.PasswordEnv == "" {
			return &settingError{base + "PROXY_USER", "Set both proxy user and password."}
		}
		if pr.Type == "http-connect" && pr.User != "" {
			return &settingError{base + "PROXY_TYPE", "Proxy authentication requires https-connect or socks5."}
		}
	}
	if s := p.SSH; s != nil {
		if err := validateEndpoint(base+"SSH_", s.Address); err != nil {
			return err
		}
		if s.User == "" {
			return &settingError{base + "SSH_USER", "Supply the SSH user."}
		}
		if s.Agent == (s.KeyFile != "") {
			return &settingError{base + "SSH_AGENT", "Use exactly one of SSH agent and key file."}
		}
		if s.Agent && s.KeyPassphraseEnv != "" {
			return &settingError{base + "SSH_KEY_PASSPHRASE", "A key passphrase requires a key file."}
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
func (p *Policy) FoldTables() bool {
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

func (p Policy) PermissionsFor(db, name string) Permissions {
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
