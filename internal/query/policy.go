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

// Normalize only the parser input. Count placeholders in the original SQL and execute it unchanged.
func (a *authorization) parserInput(sql, modes string) (string, int, error) {
	if !validSQLText(sql) {
		return "", 0, errors.New("SQL must be nonempty UTF-8 of at most 64 KiB without NUL bytes")
	}
	var noBackslash, ansi, pipes, highNot bool
	for _, mode := range strings.Split(modes, ",") {
		switch strings.TrimSpace(strings.ToUpper(mode)) {
		case "NO_BACKSLASH_ESCAPES":
			noBackslash = true
		case "ANSI", "ANSI_QUOTES":
			ansi = true
			pipes = pipes || strings.EqualFold(strings.TrimSpace(mode), "ANSI")
		case "PIPES_AS_CONCAT":
			pipes = true
		case "HIGH_NOT_PRECEDENCE":
			highNot = true
		case "", "REAL_AS_FLOAT", "IGNORE_SPACE", "ONLY_FULL_GROUP_BY", "NO_UNSIGNED_SUBTRACTION",
			"NO_DIR_IN_CREATE", "NO_AUTO_VALUE_ON_ZERO", "STRICT_TRANS_TABLES", "STRICT_ALL_TABLES",
			"NO_ZERO_IN_DATE", "NO_ZERO_DATE", "ALLOW_INVALID_DATES", "ERROR_FOR_DIVISION_BY_ZERO",
			"TRADITIONAL", "NO_ENGINE_SUBSTITUTION", "PAD_CHAR_TO_FULL_LENGTH", "TIME_TRUNCATE_FRACTIONAL":
		default:
			return "", 0, errors.New("unsupported session SQL mode")
		}
	}
	// Track the previous token across whitespace and comments.
	var prev string
	var normalized strings.Builder
	var copied, markers int
	depth, end := 0, len(sql)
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
				return "", 0, errors.New("executable comments and optimizer hints are not supported")
			}
			j := strings.Index(sql[i+2:], "*/")
			if j < 0 {
				return "", 0, errors.New("unterminated block comment")
			}
			i += j + 4
			continue
		}
		if i > end {
			return "", 0, errors.New("expected one SQL statement")
		}
		if c == ';' {
			if depth != 0 {
				return "", 0, errors.New("unexpected semicolon")
			}
			// Allow only whitespace and plain comments after the terminator. Omit the suffix from the parser input.
			end = i
			i++
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			start := i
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
				return "", 0, errors.New("unterminated quote")
			}
			// Vitess 为省略 FROM 的 SELECT 补出 dual，只有显式引用的同名标识符可能是真表。
			if (c == '`' || c == '"' && ansi) && sql[start+1:i-1] == "dual" && prev != "." && !strings.EqualFold(prev, "AS") {
				a.quotedDual = true
			}
			// Escape backticks inside double-quoted identifiers. When backslash escapes are disabled,
			// encode each literal backslash for the Vitess string lexer.
			if c == '"' && ansi {
				normalized.WriteString(sql[copied:start])
				normalized.WriteByte('`')
				name := strings.ReplaceAll(sql[start+1:i-1], `""`, `"`)
				normalized.WriteString(strings.ReplaceAll(name, "`", "``"))
				normalized.WriteByte('`')
				copied = i
			} else if c != '`' && noBackslash && strings.Contains(sql[start:i], `\`) {
				normalized.WriteString(sql[copied:start])
				normalized.WriteString(strings.ReplaceAll(sql[start:i], `\`, `\\`))
				copied = i
			}
			prev = "quoted"
			continue
		}
		if c == '(' {
			// Table and index names can also precede parentheses. Identify calls from the AST.
			prev = "("
			depth++
			i++
			continue
		}
		if c == ')' {
			depth--
			if depth < 0 {
				return "", 0, errors.New("unbalanced parentheses")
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
			// Vitess 会把未加引号的 DUAL 转成小写。限定名中的真实实体需保留原始大小写。
			if prev == "." && len(a.profile.TablePermissions) != 0 && strings.EqualFold(cur, "dual") && cur != "dual" {
				normalized.WriteString(sql[copied:start])
				normalized.WriteByte('`')
				normalized.WriteString(cur)
				normalized.WriteByte('`')
				copied = i
			}
			switch {
			case highNot && strings.EqualFold(cur, "NOT"):
				return "", 0, errors.New("HIGH_NOT_PRECEDENCE with NOT is not supported")
			case strings.EqualFold(cur, "OUTFILE"), strings.EqualFold(cur, "DUMPFILE"):
				return "", 0, errors.New("file and session operations are not supported")
			case strings.EqualFold(prev, "FOR") && (strings.EqualFold(cur, "UPDATE") || strings.EqualFold(cur, "SHARE")),
				strings.EqualFold(prev, "LOCK") && strings.EqualFold(cur, "IN"):
				return "", 0, errors.New("locking reads are not supported")
			}
			prev = cur
			continue
		}
		if c == '\\' {
			return "", 0, errors.New("mysql client metacommands are not server SQL")
		}
		if c == '?' {
			markers++
		}
		if c == ':' || strings.HasPrefix(sql[i:], "//") {
			return "", 0, errors.New("only MySQL placeholders and comments are supported")
		}
		if pipes && strings.HasPrefix(sql[i:], "||") {
			return "", 0, errors.New("PIPES_AS_CONCAT with || is not supported")
		}
		if c == '@' {
			return "", 0, errors.New("file and session operations are not supported")
		}
		prev = "symbol"
		if c == '.' {
			prev = "."
		}
		i++
	}
	if depth != 0 || prev == "" {
		return "", 0, errors.New("expected a complete SQL statement")
	}
	if copied == 0 {
		return sql[:end], markers, nil
	}
	normalized.WriteString(sql[copied:end])
	return normalized.String(), markers, nil
}
