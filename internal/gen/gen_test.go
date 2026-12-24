package gen

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

func generate(t *testing.T, lang string, answers ...string) (config.Config, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "my config.yaml")
	var out, prompts bytes.Buffer
	input := strings.NewReader(strings.Join(answers, "\n") + "\n")
	if err := Run([]string{"--lang", lang, "--output", path}, input, &out, &prompts); err != nil {
		t.Fatalf("%v\n%s", err, prompts.String())
	}
	if out.String() != "MCP_MYSQL_CONFIG_YAML="+path+"\n" || !strings.Contains(prompts.String(), path) {
		t.Fatalf("missing path %q: %s %s", path, out.String(), prompts.String())
	}
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("expected private file: %v %v", info, err)
	}
	cfg, err := config.LoadYAML(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, string(data), prompts.String()
}

func TestReadOnlyDefaults(t *testing.T) {
	cfg, yaml, log := generate(t, "en", "", "dev", "shop", "", "", "")
	p := cfg.Profiles["dev"]
	if len(cfg.Profiles) != 1 || p.Database != "shop" || p.Address != "db.invalid:3306" || p.User != "YOUR_USER" || p.Password() != "YOUR_PASSWORD" || p.Allow != (config.Permissions{Select: true}) {
		t.Fatal("unexpected defaults")
	}
	if strings.Contains(yaml, "tablePermissions") || strings.Contains(yaml, "defaultDatabase") || !strings.Contains(yaml, "permissions: [select]") || !strings.Contains(yaml, "# port: 3306") {
		t.Fatal(yaml)
	}
	for _, s := range []string{"Permission preview", "[dev] Replace host, user and password", "3306", "TLS", "SELECT"} {
		if !strings.Contains(log, s) {
			t.Fatalf("missing %s in %s", s, log)
		}
	}
}

func TestMultiProfileAndDenyByDefault(t *testing.T) {
	cfg, yaml, log := generate(t, "zh", "2", "dev", "shop，account", "2", "1", "y",
		"1", "orders,items", "2", "y", "2", "orders", "4", "n",
		"prod", "production", "4", "products,categories", "1", "", "")
	dev, prod := cfg.Profiles["dev"], cfg.Profiles["prod"]
	if !slices.Equal(dev.Databases, []string{"shop", "account"}) || dev.Database != "account" || dev.Allow != (config.Permissions{Select: true}) {
		t.Fatal("wrong database scope or defaults")
	}
	for _, table := range []string{"orders", "items"} {
		if dev.TablePermissions["shop"][table] != (config.Permissions{Select: true, Insert: true, Update: true}) {
			t.Fatal(yaml)
		}
	}
	if ops, ok := dev.TablePermissions["account"]["orders"]; !ok || ops != (config.Permissions{}) {
		t.Fatal("missing deny rule")
	}
	if prod.Allow != (config.Permissions{}) || len(prod.TablePermissions["production"]) != 2 || prod.Operations() != (config.Permissions{Select: true}) || strings.Count(yaml, "permissions: []") != 2 {
		t.Fatal(yaml)
	}
	for _, s := range []string{"配置预览", "account.orders  禁止直接访问", "shop.orders  SELECT, INSERT, UPDATE", "共 2 个连接", "[prod] 请填写"} {
		if !strings.Contains(log, s) {
			t.Fatalf("missing %s in %s", s, log)
		}
	}
}

func TestRetryInvalidInputsAndConfirmDDL(t *testing.T) {
	cfg, _, log := generate(t, "en", "33", "0", "2", "http", "Bad", "dev", "sys", "a,a", "a,*", "a,b", "3", "1", "0", "3", "?", "y",
		"1", "a.logs", "logs,logs", "logs", "5", "1,1", "6", "5", "", "5", "2", "y",
		"1", "logs", "users", "5", "1,5", "y", "n",
		"dev", "dev_proxy", "dev_ssh", "dev_default", "audit", "prod", "4", "logs", "4", "5", "3,1", "", "")
	dev := cfg.Profiles["dev"]
	if !dev.Allow.Delete || dev.Allow.DDL || dev.TablePermissions["a"]["logs"] != (config.Permissions{Insert: true}) ||
		dev.TablePermissions["a"]["users"] != (config.Permissions{Select: true, DDL: true}) ||
		cfg.Profiles["audit"].TablePermissions["prod"]["logs"] != (config.Permissions{Select: true, Update: true}) ||
		strings.Count(log, "Grant DDL?") != 2 {
		t.Fatal(log)
	}
}

func TestYAMLStringNames(t *testing.T) {
	cfg, _, log := generate(t, "en", "", "true", "001,<<", "2", "", "y", "2", "null,2026-01-01,a: b,#note,中文", "1", "", "")
	p := cfg.Profiles["true"]
	if p.Database != "<<" || p.Databases[0] != "001" || len(p.TablePermissions["<<"]) != 5 || !strings.Contains(log, "lower_case_table_names=0") {
		t.Fatal(log)
	}
}

func TestCancelAndInvalidArguments(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		args  []string
		input string
		fails bool
	}{
		{nil, "", true},
		{nil, "\ndev\nshop\n\n\n", true},
		{nil, "\ndev\nshop\n\n\nn\n", false},
		{nil, strings.Repeat("x", 70000), true},
		{[]string{"--help"}, "", false},
		{[]string{"--lang", "de"}, "", true},
		{[]string{"--unknown"}, "", true},
		{[]string{"--output", "bad\npath"}, "", true},
		{[]string{"--output", "missing/mysql.yaml"}, "", true},
		{[]string{"extra"}, "", true},
	} {
		var out bytes.Buffer
		err := Run(append([]string{"--lang", "en"}, tc.args...), strings.NewReader(tc.input), &out, &out)
		if (err != nil) != tc.fails {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if _, err := os.Lstat("mysql.yaml"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected file")
		}
	}
}

func TestDefaultPathAndExclusiveCreation(t *testing.T) {
	t.Chdir(t.TempDir())
	var out, prompts bytes.Buffer
	args := []string{"--lang", "en"}
	input := "\ndev\nshop\n\n\n\n"
	if err := Run(args, strings.NewReader(input), &out, &prompts); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.Abs("mysql.yaml")
	if err != nil || out.String() != "MCP_MYSQL_CONFIG_YAML="+path+"\n" {
		t.Fatal(out.String())
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(args, strings.NewReader(input), &out, &prompts); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatal(err)
	}
	if err := createFile(path, []byte("replacement")); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("existing file modified")
	}
	if err := os.Symlink("missing", "link.yaml"); err == nil {
		if err := Run(append(args, "--output", "link.yaml"), strings.NewReader(input), &out, &prompts); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatal(err)
		}
		if _, err := os.Stat("missing"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("followed symlink")
		}
	}
}
