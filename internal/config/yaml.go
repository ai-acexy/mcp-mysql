package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Map YAML fields to the existing parser to share defaults, permissions, routing and HTTP validation.
// Keep the mapping in memory and reject unknown keys in each group without changing the process environment.
var yamlFields = map[string]map[string]string{
	"root":    {"transport": "TRANSPORT"},
	"profile": {"host": "HOST", "port": "PORT", "database": "DATABASE", "defaultDatabase": "DEFAULT_DATABASE", "description": "DESCRIPTION", "user": "USER", "password": "PASSWORD"},
	"tls":     {"enabled": "TLS_ENABLED", "caFile": "TLS_CA_FILE", "serverName": "TLS_SERVER_NAME"},
	"proxy":   {"type": "PROXY_TYPE", "host": "PROXY_HOST", "port": "PROXY_PORT", "user": "PROXY_USER", "password": "PROXY_PASSWORD"},
	"ssh":     {"host": "SSH_HOST", "port": "SSH_PORT", "user": "SSH_USER", "agent": "SSH_AGENT", "knownHosts": "SSH_KNOWN_HOSTS", "keyFile": "SSH_KEY_FILE", "keyPassphrase": "SSH_KEY_PASSPHRASE"},
	"limits":  {"maxRows": "MAX_ROWS", "maxResultBytes": "MAX_RESULT_BYTES", "maxOpenConns": "MAX_OPEN_CONNS", "connectTimeout": "CONNECT_TIMEOUT", "queryTimeout": "QUERY_TIMEOUT"},
	"http":    {"host": "HTTP_HOST", "port": "HTTP_PORT", "path": "HTTP_PATH", "token": "HTTP_TOKEN", "allowedOrigins": "HTTP_ALLOWED_ORIGINS", "profiles": "HTTP_PROFILES"},
}

func LoadYAML(path string) (Config, error) {
	if !filepath.IsAbs(path) {
		return Config{}, errors.New("MCP_MYSQL_CONFIG_YAML requires an absolute path")
	}
	f, err := os.Open(path)
	if err != nil {
		return Config{}, errors.New("cannot open YAML configuration")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return Config{}, errors.New("expected a regular YAML file up to 1 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return Config{}, errors.New("cannot read YAML configuration")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(new(yaml.Node)) != io.EOF {
		return Config{}, errors.New("expected one valid YAML document")
	}
	values := map[string]string{}
	if err := yamlGroup(doc.Content[0], "root", prefix, values); err != nil {
		return Config{}, err
	}
	cfg, err := parseSettings(values)
	if err != nil {
		return Config{}, err
	}
	cfg.YAMLPath = path
	for name, p := range cfg.Profiles {
		p.password = values[p.PasswordEnv]
		if p.Proxy != nil {
			p.Proxy.password = values[p.Proxy.PasswordEnv]
		}
		if p.SSH != nil {
			p.SSH.passphrase = values[p.SSH.KeyPassphraseEnv]
		}
		cfg.Profiles[name] = p
	}
	return cfg, nil
}

func yamlGroup(n *yaml.Node, group, base string, values map[string]string) error {
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		return fmt.Errorf("expected a nonempty %s mapping at line %d", group, n.Line)
	}
	seen := map[string]bool{}
	var names []string
	for i := 0; i < len(n.Content); i += 2 {
		key, v := n.Content[i], n.Content[i+1]
		k := key.Value
		invalid := fmt.Errorf("invalid or duplicate %s field at line %d", group, key.Line)
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || seen[k] {
			return invalid
		}
		seen[k] = true
		switch {
		case group == "databases":
			if !alias.MatchString(k) || k == "http" || len(names) >= 32 {
				return invalid
			}
			names = append(names, k)
			if err := yamlGroup(v, "profile", prefix+strings.ToUpper(k)+"_", values); err != nil {
				return err
			}
		case group == "root" && (k == "databases" || k == "http"),
			group == "profile" && (k == "limits" || k == "proxy" || k == "ssh" || k == "tls" && v.Kind == yaml.MappingNode):
			if err := yamlGroup(v, k, base, values); err != nil {
				return err
			}
		case group == "profile" && k == "permissions":
			if v.Kind != yaml.SequenceNode {
				return invalid
			}
			allowed := []string{"select", "insert", "update", "delete", "ddl"}
			for _, op := range allowed {
				values[base+"ALLOW_"+strings.ToUpper(op)] = "false"
			}
			for _, item := range v.Content {
				op := strings.ToLower(item.Value)
				name := base + "ALLOW_" + strings.ToUpper(op)
				if item.Kind != yaml.ScalarNode || !slices.Contains(allowed, op) || values[name] == "true" {
					return invalid
				}
				values[name] = "true"
			}
		default:
			field := yamlFields[group][k]
			if group == "profile" && k == "tls" {
				field = "TLS_ENABLED"
			}
			if field == "" {
				return invalid
			}
			if v.Kind == yaml.SequenceNode && (field == "DATABASE" || field == "HTTP_PROFILES" || field == "HTTP_ALLOWED_ORIGINS") {
				var items []string
				for _, item := range v.Content {
					if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || strings.Contains(item.Value, ",") {
						return invalid
					}
					items = append(items, item.Value)
				}
				values[base+field] = strings.Join(items, ",")
			} else {
				if v.Kind != yaml.ScalarNode || v.Tag == "!!null" || v.Value == "" {
					return invalid
				}
				values[base+field] = v.Value
			}
		}
	}
	if group == "databases" {
		values[prefix+"PROFILES"] = strings.Join(names, ",")
	}
	return nil
}
