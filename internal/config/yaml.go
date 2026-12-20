package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
		return Config{}, yamlFailure("CONFIG_FILE_UNREADABLE", "Cannot open YAML configuration.", "Check the configured file and read access.", 0)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return Config{}, yamlFailure("CONFIG_FILE_UNREADABLE", "Invalid YAML file.", "Use a regular file.", 0)
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return Config{}, yamlFailure("CONFIG_FILE_UNREADABLE", "Cannot read YAML configuration.", "Check read access.", 0)
	}
	cfg, err := ParseYAML(data)
	if err == nil {
		cfg.YAMLPath = path
	}
	return cfg, err
}

// ParseYAML 供文件加载和生成器共用，不读取进程环境或连接数据库。
func ParseYAML(data []byte) (Config, error) {
	if len(data) > 1<<20 {
		return Config{}, yamlFailure("CONFIG_FILE_TOO_LARGE", "Configuration exceeds 1 MiB.", "Reduce the YAML file size.", 0)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		// 解析器错误可能包含原文，只提取行号。
		var line int
		fmt.Sscanf(err.Error(), "yaml: line %d:", &line)
		return Config{}, yamlFailure("YAML_SYNTAX_ERROR", "Cannot parse YAML.", "Check indentation, quotes and list delimiters.", line)
	}
	if len(doc.Content) != 1 || dec.Decode(new(yaml.Node)) != io.EOF {
		return Config{}, yamlFailure("YAML_SYNTAX_ERROR", "Expected one YAML document.", "Remove extra documents or trailing content.", 0)
	}
	values := map[string]string{}
	s := yamlSettings{values: values, fields: map[string]location{}, rules: map[string]TablePermissions{}, foldConflicts: map[string]*ValidationError{}}
	s.group(location{node: doc.Content[0], path: "$"}, "root", prefix)
	if len(s.Issues) > 0 {
		return Config{}, &s.ValidationError
	}
	cfg, err := parseSettings(values, s.rules)
	if err != nil {
		var invalid *settingError
		if errors.As(err, &invalid) {
			if field, ok := s.fields[invalid.key]; ok {
				s.add(field, "INVALID_FIELD_VALUE", "Invalid or conflicting setting.", invalid.hint, 0)
				return Config{}, &s.ValidationError
			}
		}
		return Config{}, yamlFailure("INVALID_FIELD_VALUE", "Configuration validation failed.", err.Error(), 0)
	}
	cfg.foldConflicts = s.foldConflicts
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

type yamlSettings struct {
	ValidationError
	values        map[string]string
	fields        map[string]location
	rules         map[string]TablePermissions
	foldConflicts map[string]*ValidationError
}

func (s *yamlSettings) group(l location, group, base string) {
	n := l.node
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		s.add(l, "INVALID_FIELD_TYPE", "Expected a nonempty "+group+" mapping.", "Check indentation and field names.", 0)
		return
	}
	seen := map[string]int{}
	var names []string
	var groups location
	for i := 0; i < len(n.Content); i += 2 {
		key, v := n.Content[i], n.Content[i+1]
		k := key.Value
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			s.add(l.child(key, ""), "INVALID_FIELD_TYPE", "Expected a string key.", "Use a named field.", 0)
			continue
		}
		if prior := seen[k]; prior != 0 {
			s.add(l.child(key, ""), "DUPLICATE_FIELD", "Duplicate mapping key.", "Keep only one occurrence of this key.", prior)
			continue
		}
		seen[k] = key.Line
		field := l.child(v, "."+k)
		if group == "root" {
			field.path = k
		}
		switch {
		case group == "databases":
			if !ValidProfileAlias(k) || len(names) >= 32 {
				s.add(l.child(key, ""), "INVALID_FIELD_VALUE", "Invalid profile alias or too many profiles.", "Use up to 32 unique lowercase aliases, excluding http.", 0)
				continue
			}
			names = append(names, k)
			field.profile = k
			s.group(field, "profile", prefix+strings.ToUpper(k)+"_")
		case group == "root" && (k == "databases" || k == "http"),
			group == "profile" && (k == "limits" || k == "proxy" || k == "ssh" || k == "tls" && v.Kind == yaml.MappingNode):
			// 组合配置缺少子字段时，仍可定位到所属映射。
			if k == "ssh" || k == "proxy" {
				for _, suffix := range yamlFields[k] {
					s.fields[base+suffix] = field
				}
			}
			s.group(field, k, base)
		case group == "profile" && k == "permissions":
			ops := s.permissions(field).Names()
			for _, op := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "DDL"} {
				s.values[base+"ALLOW_"+op] = strconv.FormatBool(slices.Contains(ops, op))
			}
		case group == "profile" && k == "tablePermissions":
			groups = field
		default:
			name := yamlFields[group][k]
			if group == "profile" && k == "tls" {
				name = "TLS_ENABLED"
			}
			if name == "" {
				s.add(l.child(key, ""), "UNKNOWN_FIELD", "Unknown "+group+" field.", "Check the field spelling and indentation.", 0)
				continue
			}
			s.fields[base+name] = field
			if v.Kind == yaml.SequenceNode && (name == "DATABASE" || name == "HTTP_PROFILES" || name == "HTTP_ALLOWED_ORIGINS") {
				var items []string
				for j, item := range v.Content {
					if item.Kind != yaml.ScalarNode || item.Tag != "!!str" || strings.Contains(item.Value, ",") {
						s.add(field.item(item, j), "INVALID_FIELD_TYPE", "Invalid list entry.", "Use a string without commas.", 0)
						continue
					}
					items = append(items, item.Value)
				}
				s.values[base+name] = strings.Join(items, ",")
			} else if v.Kind != yaml.ScalarNode || v.Tag == "!!null" || v.Value == "" {
				s.add(field, "INVALID_FIELD_TYPE", "Expected a nonempty scalar.", "Supply a value of the correct type.", 0)
			} else {
				s.values[base+name] = v.Value
			}
		}
	}
	switch group {
	case "root":
		if seen["databases"] == 0 {
			s.add(l, "MISSING_FIELD", "Missing databases.", "Define at least one database profile.", 0)
		}
	case "databases":
		s.values[prefix+"PROFILES"] = strings.Join(names, ",")
	case "profile":
		for _, name := range []string{"host", "user", "password", "database"} {
			if seen[name] == 0 {
				s.add(l.child(n, "."+name), "MISSING_FIELD", "Required profile field missing.", "Supply the missing field.", 0)
			}
		}
		dbs, err := list(s.values[base+"DATABASE"])
		if seen["database"] != 0 && (err != nil || slices.ContainsFunc(dbs, func(db string) bool { return !ValidDatabase(db) })) {
			s.add(s.fields[base+"DATABASE"], "INVALID_FIELD_VALUE", "Invalid database list.", "Use distinct, non-system database names without wildcards.", 0)
		} else if groups.node != nil && len(dbs) > 0 {
			var conflicts ValidationError
			s.rules[l.profile] = s.tableGroups(groups, dbs, &conflicts)
			if len(s.rules[l.profile]) > 0 {
				field := s.fields[base+"DATABASE"]
				seen := map[string]int{}
				for i, db := range dbs {
					entry := field
					if field.node.Kind == yaml.SequenceNode {
						entry = field.item(field.node.Content[i], i)
					}
					conflicts.checkName(entry, db, seen)
				}
				if len(conflicts.Issues) > 0 {
					s.foldConflicts[l.profile] = &conflicts
				}
			}
		}
	}
}

func yamlFailure(code, message, hint string, line int) error {
	return &ValidationError{Issues: []Issue{{Code: code, Path: "$", Message: message, Hint: hint, Line: line}}}
}
