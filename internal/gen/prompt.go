package gen

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

type dialog struct {
	language
	in         *bufio.Scanner
	out        io.Writer
	err        error
	inputBytes int
}

func (d *dialog) print(format string, args ...any) {
	if d.err == nil {
		_, d.err = fmt.Fprintf(d.out, format, args...)
	}
}

func (d *dialog) ask(question string) string {
	d.print("%s: ", question)
	if d.err != nil {
		return ""
	}
	if !d.in.Scan() {
		d.err = errors.New(d.text("Input ended. No file created.", "输入已结束，未生成文件。"))
		if d.in.Err() != nil {
			d.err = errors.New(d.text("Cannot read input. Check the line length.", "读取输入失败，请检查输入行长度。"))
		}
		return ""
	}
	d.inputBytes += len(d.in.Bytes()) + 1
	if d.inputBytes > 1<<20 {
		d.err = errors.New(d.text("Input exceeds 1 MiB.", "输入超过 1 MiB。"))
		return ""
	}
	return strings.TrimSpace(d.in.Text())
}

func (d *dialog) number(question string, maxValue, fallback int) int {
	if fallback != 0 {
		question += fmt.Sprintf(" [%d]", fallback)
	}
	for d.err == nil {
		s := d.ask(question)
		if s == "" && fallback != 0 {
			return fallback
		}
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= maxValue {
			return n
		}
		d.print(d.text("Enter a number from 1 to %d.\n", "请输入 1 到 %d 之间的数字。\n"), maxValue)
	}
	return 1
}

func (d *dialog) confirm(question string, fallback bool) bool {
	if fallback {
		question += " [Y/n]"
	} else {
		question += " [y/N]"
	}
	for d.err == nil {
		switch strings.ToLower(d.ask(question)) {
		case "":
			return fallback && d.err == nil
		case "y", "yes", "是":
			return true
		case "n", "no", "否":
			return false
		}
		d.print("%s", d.text("Enter y or n.\n", "请输入 y 或 n。\n"))
	}
	return false
}

func (d *dialog) database(question string, dbs []string) string {
	if len(dbs) == 1 {
		return dbs[0]
	}
	for i, name := range dbs {
		d.print("  %d. %s\n", i+1, name)
	}
	return dbs[d.number(question, len(dbs), 1)-1]
}

func splitList(s string, valid func(string) bool) []string {
	items := strings.Split(strings.ReplaceAll(s, "，", ","), ",")
	seen := make(map[string]bool)
	for i, item := range items {
		item = strings.TrimSpace(item)
		if seen[item] || strings.IndexFunc(item, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 || !valid(item) {
			return nil
		}
		seen[item] = true
		items[i] = item
	}
	return items
}

func (d *dialog) choosePermissions(defaults bool) []string {
	label, fallback := d.text("Table permissions (replace defaults)", "表权限（完整覆盖默认权限）"), 0
	if defaults {
		label, fallback = d.text("Default permissions", "默认权限"), 1
	}
	for d.err == nil {
		d.print("%s\n", d.text(
			"  1. Read only          SELECT\n  2. Read and write     SELECT, INSERT, UPDATE\n  3. Include deletion   SELECT, INSERT, UPDATE, DELETE\n  4. No access          []\n  5. Custom",
			"  1. 只读          SELECT\n  2. 读写          SELECT, INSERT, UPDATE\n  3. 读写及删除    SELECT, INSERT, UPDATE, DELETE\n  4. 禁止访问      []\n  5. 自定义权限"))
		switch d.number(label, 5, fallback) {
		case 1:
			return []string{"SELECT"}
		case 2:
			return []string{"SELECT", "INSERT", "UPDATE"}
		case 3:
			return []string{"SELECT", "INSERT", "UPDATE", "DELETE"}
		case 4:
			return nil
		}
		for d.err == nil {
			d.print("  1. SELECT   2. INSERT   3. UPDATE   4. DELETE   5. DDL\n")
			s := d.ask(d.text("Operations (comma-separated numbers)", "操作编号（逗号分隔）"))
			numbers := splitList(s, func(item string) bool { return len(item) == 1 && item[0] >= '1' && item[0] <= '5' })
			if numbers == nil {
				d.print("%s", d.text("Use distinct numbers from 1 to 5.\n", "请输入 1 到 5 的编号，不能重复。\n"))
				continue
			}
			var ops config.Permissions
			flags := []*bool{&ops.Select, &ops.Insert, &ops.Update, &ops.Delete, &ops.DDL}
			for _, n := range numbers {
				*flags[n[0]-'1'] = true
			}
			if ops.DDL && !d.confirm(d.text("DDL can change database structures. Grant DDL?", "DDL 可修改数据库对象结构。确认授予 DDL 权限？"), false) {
				break
			}
			return ops.Names()
		}
	}
	return nil
}

func availableAlias(name string, profiles []profile) bool {
	if !config.ValidProfileAlias(name) {
		return false
	}
	// 展平配置时，代理或跳板的 HOST 等字段可能与另一连接的字段重名。
	for _, p := range profiles {
		if name == p.name || name == p.name+"_ssh" || p.name == name+"_ssh" ||
			name == p.name+"_proxy" || p.name == name+"_proxy" {
			return false
		}
	}
	return true
}

func (d *dialog) readProfile(previous []profile) profile {
	var p profile
	for d.err == nil {
		p.name = d.ask(d.text("Profile name", "连接名称"))
		if availableAlias(p.name, previous) {
			break
		}
		d.print("%s", d.text("Use a unique alias matching ^[a-z][a-z0-9_]{0,47}$. Avoid http and conflicting aliases such as dev and dev_ssh.\n",
			"名称需符合 ^[a-z][a-z0-9_]{0,47}$，不能重复、使用 http 或存在 dev 与 dev_ssh 这类冲突。\n"))
	}
	for d.err == nil {
		s := d.ask(d.text("Allowed databases (comma-separated)", "授权数据库名称（多个用逗号分隔）"))
		p.databases = splitList(s, config.ValidDatabase)
		if p.databases != nil {
			break
		}
		d.print("%s", d.text("Use distinct, exact non-system database names of 1–64 characters.\n", "请输入不重复的非系统库名，长度 1–64 个字符，不支持通配符。\n"))
	}
	if d.err != nil {
		return p
	}
	p.defaultDB = d.database(d.text("Default database", "默认数据库"), p.databases)
	d.print("%s", d.text("All listed databases share these defaults, including future tables.\n", "所有已选库共享默认权限，未单独配置的表和未来新增的表都会继承。\n"))
	p.permissions = d.choosePermissions(true)
	if len(p.permissions) == 0 {
		d.print("%s", d.text("Grant access to at least one table to enable this profile.\n", "默认禁止访问，请至少为一张表授予权限以启用此连接。\n"))
	} else if !d.confirm(d.text("Set table-specific permissions?", "是否设置表级权限？"), false) {
		return p
	}
	seen := map[[2]string]bool{}
	for d.err == nil {
		db := d.database(d.text("Database for this group", "表所属数据库"), p.databases)
		var tables []string
		for d.err == nil {
			s := d.ask(fmt.Sprintf(d.text("Table names in %s (comma-separated)", "%s 中的表名（多个用逗号分隔）"), db))
			tables = splitList(s, func(name string) bool {
				return config.ValidTableName(name) && !seen[[2]string{db, name}]
			})
			if tables != nil {
				break
			}
			d.print("%s", d.text("Use distinct, unassigned table names of 1–64 characters without a database prefix or wildcard.\n", "请输入尚未分组的表名，长度 1–64 个字符，不能重复或包含库名前缀、通配符。\n"))
		}
		ops := d.choosePermissions(false)
		for d.err == nil && len(ops) == 0 && len(p.permissions) == 0 {
			d.print("%s", d.text("Already denied by default. Choose an operation to grant.\n", "默认已禁止访问，请选择要授予的操作。\n"))
			ops = d.choosePermissions(false)
		}
		for _, table := range tables {
			seen[[2]string{db, table}] = true
		}
		p.groups = append(p.groups, tableGroup{db, tables, ops})
		d.print("  %s [%s]  %s\n", db, strings.Join(tables, ", "), d.display(ops))
		if !d.confirm(d.text("Add another table group?", "是否继续添加表级权限？"), false) {
			break
		}
	}
	return p
}
