package config

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type Issue struct {
	Code        string `json:"code"`
	Path        string `json:"path"`
	Line        int    `json:"line,omitempty"`
	Column      int    `json:"column,omitempty"`
	RelatedLine int    `json:"relatedLine,omitempty"`
	Message     string `json:"message"`
	Hint        string `json:"hint"`
	Profile     string `json:"-"`
}

func ValidTableName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 64 &&
		strings.TrimSpace(name) == name && !strings.ContainsAny(name, "*./\\\x00\r\n")
}

type ValidationError struct {
	Issues    []Issue
	Truncated bool
}

const maxIssues = 20

func (e *ValidationError) Merge(other *ValidationError) {
	n := min(maxIssues-len(e.Issues), len(other.Issues))
	e.Issues = append(e.Issues, other.Issues[:n]...)
	e.Truncated = e.Truncated || other.Truncated || n < len(other.Issues)
}

func (e *ValidationError) Error() string {
	i := e.Issues[0]
	return fmt.Sprintf("%s at %s (line %d): %s %s", i.Code, i.Path, i.Line, i.Message, i.Hint)
}

type location struct {
	node          *yaml.Node
	path, profile string
}

func (l location) child(n *yaml.Node, suffix string) location {
	return location{n, l.path + suffix, l.profile}
}

func (l location) item(n *yaml.Node, index int) location {
	return l.child(n, fmt.Sprintf("[%d]", index))
}

func (e *ValidationError) add(l location, code, message, hint string, related int) {
	if len(e.Issues) >= maxIssues {
		e.Truncated = true
		return
	}
	i := Issue{Code: code, Path: l.path, Profile: l.profile, Message: message, Hint: hint, RelatedLine: related}
	if l.node != nil {
		i.Line, i.Column = l.node.Line, l.node.Column
	}
	e.Issues = append(e.Issues, i)
}

func (e *ValidationError) permissions(l location) Permissions {
	var p Permissions
	if l.node.Kind != yaml.SequenceNode {
		e.add(l, "INVALID_FIELD_TYPE", "Expected a permission list.", "Use a list such as [select] or [] to deny access.", 0)
		return p
	}
	for j, n := range l.node.Content {
		var flag *bool
		switch strings.ToLower(n.Value) {
		case "select":
			flag = &p.Select
		case "insert":
			flag = &p.Insert
		case "update":
			flag = &p.Update
		case "delete":
			flag = &p.Delete
		case "ddl":
			flag = &p.DDL
		}
		if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || flag == nil {
			e.add(l.item(n, j), "UNKNOWN_PERMISSION", "Unsupported permission name.", "Use select, insert, update, delete or ddl.", 0)
		} else if *flag {
			e.add(l.item(n, j), "DUPLICATE_PERMISSION", "Permission listed twice.", "Remove the duplicate operation.", 0)
		} else {
			*flag = true
		}
	}
	return p
}

// 这里只记录依赖服务器模式的问题。区分大小写的实例允许这些名称。
func (c Config) FoldConflicts(profile string) *ValidationError {
	return c.foldConflicts[profile]
}

func (e *ValidationError) checkName(l location, name string, seen map[string]int) {
	if !asciiName(name) {
		e.add(l, "TABLE_NAME_CONFLICT", "Non-ASCII name cannot be matched safely with lower_case_table_names=1 or 2.", "Use ASCII database and table names for table permissions on this server.", 0)
		return
	}
	key := strings.ToLower(name)
	if line := seen[key]; line != 0 {
		e.add(l, "TABLE_NAME_CONFLICT", "Names differ only by case with lower_case_table_names=1 or 2.", "Keep one declaration for this database or table and combine its permissions.", line)
		return
	}
	seen[key] = l.node.Line
}

func (e *ValidationError) tableGroups(l location, dbs []string, conflicts *ValidationError) TablePermissions {
	if l.node.Kind != yaml.SequenceNode {
		e.add(l, "INVALID_FIELD_TYPE", "Expected a list of table permission groups.", "Give each group permissions and tables.", 0)
		return nil
	}
	if len(l.node.Content) == 0 {
		return nil
	}
	rules := TablePermissions{}
	lines := map[[2]string]int{}
	folded := map[string]map[string]int{}
	for j, g := range l.node.Content {
		group := l.item(g, j)
		if g.Kind != yaml.MappingNode {
			e.add(group, "INVALID_FIELD_TYPE", "Expected a permission group.", "Give each group permissions and tables.", 0)
			continue
		}
		var allow Permissions
		var tables location
		seen := map[string]int{}
		for k := 0; k < len(g.Content); k += 2 {
			key, value := g.Content[k], g.Content[k+1]
			if key.Tag != "!!str" || (key.Value != "permissions" && key.Value != "tables") {
				e.add(group.child(key, ""), "UNKNOWN_FIELD", "Unknown permission group field.", "Only permissions and tables are allowed.", 0)
				continue
			}
			field := group.child(value, "."+key.Value)
			if line := seen[key.Value]; line != 0 {
				e.add(field, "DUPLICATE_FIELD", "Duplicate group field.", "Keep one declaration.", line)
				continue
			}
			seen[key.Value] = key.Line
			if key.Value == "permissions" {
				allow = e.permissions(field)
			} else {
				tables = field
			}
		}
		for _, name := range []string{"permissions", "tables"} {
			if seen[name] == 0 {
				e.add(group.child(g, "."+name), "MISSING_FIELD", "Missing required group field.", "Specify both permissions and tables.", 0)
			}
		}
		if tables.node == nil {
			continue
		}
		addTables := func(db string, entries location) {
			if entries.node.Kind != yaml.SequenceNode || len(entries.node.Content) == 0 {
				e.add(entries, "EMPTY_TABLE_LIST", "Expected a nonempty table list.", "List exact table names or remove the group.", 0)
				return
			}
			if rules[db] == nil {
				rules[db] = map[string]Permissions{}
				folded[db] = map[string]int{}
			}
			for i, t := range entries.node.Content {
				name := t.Value
				if t.Kind != yaml.ScalarNode || t.Tag != "!!str" || !ValidTableName(name) {
					e.add(entries.item(t, i), "INVALID_TABLE_NAME", "Invalid table name.", "Use an exact unqualified name of 1–64 characters without wildcards.", 0)
					continue
				}
				id := [2]string{db, name}
				if prior := lines[id]; prior != 0 {
					e.add(entries.item(t, i), "DUPLICATE_TABLE_PERMISSION", "Table already assigned to a permission group.", "Declare the table only once in this database.", prior)
					continue
				}
				conflicts.checkName(entries.item(t, i), name, folded[db])
				lines[id] = t.Line
				rules[db][name] = allow
			}
		}
		n := tables.node
		switch n.Kind {
		case yaml.SequenceNode:
			if len(dbs) != 1 {
				e.add(tables, "TABLE_DATABASE_REQUIRED", "A simple table list requires one database.", "Map database names to table lists for a multi-database profile.", 0)
			} else {
				addTables(dbs[0], tables)
			}
		case yaml.MappingNode:
			if len(n.Content) == 0 {
				e.add(tables, "EMPTY_TABLE_LIST", "Empty database mapping.", "Specify at least one database and table.", 0)
			}
			used := map[string]int{}
			for i := 0; i < len(n.Content); i += 2 {
				key, v := n.Content[i], n.Content[i+1]
				db := key.Value
				if key.Tag != "!!str" || !slices.Contains(dbs, db) {
					e.add(tables.child(key, ""), "TABLE_DATABASE_NOT_ALLOWED", "Database not declared in this profile.", "Use a database listed in database.", 0)
					continue
				}
				field := tables.child(v, "."+db)
				if prior := used[db]; prior != 0 {
					e.add(field, "DUPLICATE_FIELD", "Duplicate database key.", "Combine table lists for this database.", prior)
					continue
				}
				used[db] = key.Line
				addTables(db, field)
			}
		default:
			e.add(tables, "INVALID_FIELD_TYPE", "Invalid tables field.", "Use a table list or a database-to-table-list mapping.", 0)
		}
	}
	return rules
}
