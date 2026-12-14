package query

import (
	"errors"
	"strings"
	"unicode/utf8"
)

func space(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}
func word(c byte) bool {
	return c > 127 || c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func validSQLText(sql string) bool {
	return len(sql) > 0 && len(sql) <= 64<<10 && utf8.ValidString(sql) && strings.IndexByte(sql, 0) < 0
}

// 词法预检只约束输入形式，语义授权由语法树负责。
func preflight(sql, modes string) error {
	if !validSQLText(sql) {
		return errors.New("SQL must be nonempty UTF-8 of at most 64 KiB without NUL bytes")
	}
	noBackslash, ansi := false, false
	for _, mode := range strings.Split(modes, ",") {
		switch strings.TrimSpace(strings.ToUpper(mode)) {
		case "NO_BACKSLASH_ESCAPES":
			noBackslash = true
		case "ANSI_QUOTES", "ANSI":
			ansi = true
		}
	}
	// 只需记住上一个有效词，空白和注释不会打断相邻关键字。
	var prev string
	depth, ended := 0, false
	for i := 0; i < len(sql); {
		c := sql[i]
		if space(c) {
			i++
			continue
		}
		if c == '#' || c == '-' && i+2 < len(sql) && sql[i+1] == '-' && (sql[i+2] <= 32 || sql[i+2] == 127) {
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(sql) && sql[i+1] == '*' {
			if strings.HasPrefix(sql[i:], "/*!") || strings.HasPrefix(sql[i:], "/*M!") || strings.HasPrefix(sql[i:], "/*m!") ||
				strings.HasPrefix(sql[i:], "/*+") {
				return errors.New("executable comments and optimizer hints are not supported")
			}
			j := strings.Index(sql[i+2:], "*/")
			if j < 0 {
				return errors.New("unterminated block comment")
			}
			i += j + 4
			continue
		}
		if ended {
			return errors.New("expected one SQL statement")
		}
		if c == ';' {
			if depth != 0 {
				return errors.New("unexpected semicolon")
			}
			ended = true
			i++
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			allowEscape := !noBackslash && (c == '\'' || (c == '"' && !ansi))
			closed := false
			i++
			for i < len(sql) {
				if sql[i] == '\\' && allowEscape {
					i += 2
					continue
				}
				if sql[i] == c {
					if i+1 < len(sql) && sql[i+1] == c {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return errors.New("unterminated quote")
			}
			prev = "quoted"
			continue
		}
		if c == '(' {
			if strings.EqualFold(prev, "GET_LOCK") || strings.EqualFold(prev, "RELEASE_LOCK") ||
				strings.EqualFold(prev, "RELEASE_ALL_LOCKS") || strings.EqualFold(prev, "LOAD_FILE") ||
				strings.EqualFold(prev, "SLEEP") || strings.EqualFold(prev, "BENCHMARK") {
				return errors.New("disallowed function")
			}
			prev = "("
			depth++
			i++
			continue
		}
		if c == ')' {
			depth--
			if depth < 0 {
				return errors.New("unbalanced parentheses")
			}
			prev = ")"
			i++
			continue
		}
		if word(c) {
			start := i
			for i < len(sql) && word(sql[i]) {
				i++
			}
			cur := sql[start:i]
			switch {
			case strings.EqualFold(cur, "REFERENCES"):
				return errors.New("foreign key definitions are not supported")
			case strings.EqualFold(cur, "OUTFILE"), strings.EqualFold(cur, "DUMPFILE"):
				return errors.New("file and session operations are not supported")
			case strings.EqualFold(prev, "FOR") && (strings.EqualFold(cur, "UPDATE") || strings.EqualFold(cur, "SHARE")),
				strings.EqualFold(prev, "LOCK") && strings.EqualFold(cur, "IN"):
				return errors.New("locking reads are not supported")
			}
			prev = cur
			continue
		}
		if c == '\\' {
			return errors.New("mysql client metacommands are not server SQL")
		}
		if c == '@' {
			return errors.New("file and session operations are not supported")
		}
		prev = "symbol"
		i++
	}
	if depth != 0 || prev == "" {
		return errors.New("expected a complete SQL statement")
	}
	return nil
}
