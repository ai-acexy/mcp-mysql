// Package gen 通过本地交互生成 MySQL MCP 的 YAML 权限配置。
package gen

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

// Run 只处理 gen 的参数，不加载当前服务配置。
func Run(args []string, in io.Reader, out, prompts io.Writer) error {
	flags := flag.NewFlagSet("gen", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	lang := flags.String("lang", "", "")
	output := flags.String("output", "mysql.yaml", "")
	err := flags.Parse(args)
	l := language(*lang)
	if l == "" {
		l = systemLanguage()
	}
	usage := "mysql-mcp gen [--lang zh|en] [--output mysql.yaml]"
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, usage)
		fmt.Fprintln(out, l.text("Generate a new permissions file offline. Language defaults to the system language. Existing files are never overwritten.",
			"离线生成权限配置文件。默认跟随系统语言，中文统一显示简体。不会覆盖已有文件。"))
		return nil
	}
	if err != nil || flags.NArg() != 0 || (l != "en" && l != "zh") || strings.TrimSpace(*output) == "" {
		return fmt.Errorf("%s %s", l.text("Invalid arguments. Usage:", "参数无效。用法："), usage)
	}
	path, err := filepath.Abs(*output)
	if err != nil {
		return fmt.Errorf("%s %w", l.text("Cannot resolve output path.", "无法解析输出路径。"), err)
	}
	// 成功时路径会作为一行环境变量输出，避免控制字符改变终端或注入额外行。
	if strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return errors.New(l.text("Output path contains control characters.", "输出路径中含有控制字符。"))
	}
	exists := fmt.Errorf(l.text("File already exists. Choose another --output path: %s", "文件已存在，请用 --output 指定其他路径：%s"), path)
	if _, err := os.Lstat(path); err == nil {
		return exists
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s %w", l.text("Cannot inspect output path.", "无法检查输出路径。"), err)
	}
	if parent, err := os.Stat(filepath.Dir(path)); err != nil || !parent.IsDir() {
		return fmt.Errorf(l.text("Choose an accessible output directory: %s", "请选择已存在且可访问的输出目录：%s"), filepath.Dir(path))
	}

	d := dialog{language: l, in: bufio.NewScanner(in), out: prompts}
	d.print("%s\n\n", l.text("MySQL MCP configuration generator\nNo database connection is made. Fill in connection details later.\nPress Enter for defaults or Ctrl+C to cancel.",
		"MySQL MCP 配置生成器\n此过程不会连接数据库，连接信息请在生成后手动填写。\n按 Enter 使用默认值，按 Ctrl+C 取消。"))
	count := d.number(l.text("Number of database connections", "需要配置多少个数据库连接？"), 32, 1)
	var profiles []profile
	for i := 1; i <= count && d.err == nil; i++ {
		d.print(l.text("\nProfile %d/%d\n", "\n数据库连接 %d/%d\n"), i, count)
		profiles = append(profiles, d.readProfile(profiles))
	}
	if d.err != nil {
		return d.err
	}
	data, err := encode(profiles)
	if err != nil {
		return fmt.Errorf("%s %w", l.text("Cannot encode YAML.", "无法生成 YAML。"), err)
	}
	cfg, err := config.ParseYAML(data)
	if err != nil {
		return fmt.Errorf("%s %w", l.text("Generated YAML failed validation.", "生成的 YAML 未通过校验。"), err)
	}
	d.preview(profiles, cfg)
	save := d.confirm(fmt.Sprintf(l.text("Create %s?", "确认生成 %s？"), path), true)
	if d.err != nil {
		return d.err
	}
	if !save {
		d.print("%s\n", l.text("Cancelled. No file created.", "已取消，未生成文件。"))
		return d.err
	}
	if err := createFile(path, data); err != nil {
		if errors.Is(err, os.ErrExist) {
			return exists
		}
		return fmt.Errorf("%s %w", l.text("Cannot create configuration file.", "无法创建配置文件。"), err)
	}
	d.print(l.text("\nCreated %s\n", "\n配置文件已生成 %s\n"), path)
	for _, p := range profiles {
		d.print(l.text("  [%s] Replace host, user and password.\n", "  [%s] 请填写 host、user 和 password。\n"), p.name)
	}
	d.print("%s\n", l.text("Set port if different from 3306. Enable verified TLS for remote connections.\nKeep credentials out of version control. Connectivity and table names have not been verified.\nSet this environment variable in your MCP client:",
		"非默认端口请填写 port（默认 3306）。远程连接建议启用 TLS 验证。\n请勿将凭据提交到代码仓库。尚未验证数据库连接和实际表名。\n请在 MCP 客户端设置以下环境变量："))
	_, err = fmt.Fprintf(out, "MCP_MYSQL_CONFIG_YAML=%s\n", path)
	return errors.Join(d.err, err)
}

func (d *dialog) display(ops []string) string {
	if len(ops) == 0 {
		return d.text("No direct access", "禁止直接访问")
	}
	return strings.Join(ops, ", ")
}

func (d *dialog) preview(profiles []profile, cfg config.Config) {
	d.print("\n%s\n", d.text("Permission preview", "配置预览"))
	var databases, tables int
	for _, p := range profiles {
		databases += len(p.databases)
		d.print("\n[%s]\n", p.name)
		d.print(d.text("  Databases: %s (default: %s)\n  Default permissions: %s\n", "  授权数据库：%s（默认库：%s）\n  默认权限：%s\n"),
			strings.Join(p.databases, ", "), p.defaultDB, d.display(p.permissions))
		for _, group := range p.groups {
			for _, table := range group.tables {
				d.print("    %s.%s  %s\n", group.database, table, d.display(group.permissions))
				tables++
			}
		}
		if cfg.FoldConflicts(p.name) != nil {
			d.print("%s\n", d.text("  Warning: these names require lower_case_table_names=0.", "  注意：这些名称要求 lower_case_table_names=0。"))
		}
	}
	d.print(d.text("\nProfiles: %d, databases: %d, tables with overrides: %d\n", "\n共 %d 个连接，%d 个数据库，%d 张表单独配置了权限。\n"), len(profiles), databases, tables)
}
