package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

func TestGenCLI(t *testing.T) {
	if os.Getenv("MCP_TEST_GEN_CHILD") == "1" {
		os.Args = append([]string{os.Args[0]}, flag.Args()...)
		main()
		os.Exit(0)
	}

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestGenCLI$", "--"}, args...)...)
		cmd.Dir = dir
		// 无效的现有配置不应影响 gen 或 --version。
		cmd.Env = []string{"MCP_TEST_GEN_CHILD=1", "MCP_MYSQL_CONFIG_YAML=missing"}
		return cmd
	}
	cmd := command("gen", "--lang", "zh")
	cmd.Stdin = strings.NewReader("\ndev\nshop\n\n\n\n")
	var prompts bytes.Buffer
	cmd.Stderr = &prompts
	stdout, err := cmd.Output()
	if err != nil || !strings.Contains(prompts.String(), "配置预览") {
		t.Fatalf("%v: %s", err, prompts.String())
	}
	path := strings.TrimPrefix(strings.TrimSpace(string(stdout)), "MCP_MYSQL_CONFIG_YAML=")
	cfg, err := config.LoadYAML(path)
	if err != nil || filepath.Base(path) != "mysql.yaml" || cfg.Profiles["dev"].Database != "shop" {
		t.Fatalf("%v: %s", err, stdout)
	}
	if version, err := command("--version").Output(); err != nil || !strings.HasPrefix(string(version), "mysql-mcp ") {
		t.Fatalf("%v: %s", err, version)
	}
	if check, err := command("--check", "dev").CombinedOutput(); err == nil || !bytes.Contains(check, []byte("absolute path")) {
		t.Fatalf("%v: %s", err, check)
	}

	if runtime.GOOS == "windows" {
		return
	}
	cmd = command("gen", "--lang", "en", "--output", "cancel.yaml")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	prompt, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(prompt).ReadString(':'); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || ctx.Err() != nil {
		t.Fatalf("expected cancellation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cancel.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created file on interruption")
	}
}
