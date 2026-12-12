package query

import (
	"errors"
	"strings"
	"unicode/utf8"
)

type token struct {
	text  string
	depth int
}

func space(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}
func word(c byte) bool {
	return c > 127 || c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// 词法预检只约束输入形式，语义授权由语法树负责。
func preflight(sql, modes string) error {
	if len(sql) == 0 || len(sql) > 64<<10 || !utf8.ValidString(sql) || strings.ContainsRune(sql, 0) {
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
	var toks []token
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
			toks = append(toks, token{"quoted", depth})
			continue
		}
		if c == '(' {
			toks = append(toks, token{"(", depth})
			depth++
			i++
			continue
		}
		if c == ')' {
			depth--
			if depth < 0 {
				return errors.New("unbalanced parentheses")
			}
			toks = append(toks, token{")", depth})
			i++
			continue
		}
		if word(c) {
			start := i
			for i < len(sql) && word(sql[i]) {
				i++
			}
			toks = append(toks, token{strings.ToUpper(sql[start:i]), depth})
			continue
		}
		if c == '\\' {
			return errors.New("mysql client metacommands are not server SQL")
		}
		toks = append(toks, token{string(c), depth})
		i++
	}
	if depth != 0 || len(toks) == 0 {
		return errors.New("expected a complete SQL statement")
	}
	for i, t := range toks {
		switch t.text {
		case "REFERENCES":
			return errors.New("foreign key definitions are not supported")
		case "OUTFILE", "DUMPFILE", "@":
			return errors.New("file and session operations are not supported")
		case "FOR":
			if i+1 < len(toks) && (toks[i+1].text == "UPDATE" || toks[i+1].text == "SHARE") {
				return errors.New("locking reads are not supported")
			}
		case "LOCK":
			if i+1 < len(toks) && toks[i+1].text == "IN" {
				return errors.New("locking reads are not supported")
			}
		case "GET_LOCK", "RELEASE_LOCK", "RELEASE_ALL_LOCKS", "LOAD_FILE", "SLEEP", "BENCHMARK":
			if i+1 < len(toks) && toks[i+1].text == "(" {
				return errors.New("disallowed function")
			}
		}
	}
	return nil
}
