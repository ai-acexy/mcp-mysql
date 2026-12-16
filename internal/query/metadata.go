package query

import (
	"slices"
	"strconv"
	"strings"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	ast "vitess.io/vitess/go/vt/sqlparser"
)

// Exempt only the single metadata source in a top-level SELECT from ordinary table checks.
type metadataQuery struct {
	source  *ast.AliasedTableExpr
	table   ast.TableName
	where   ast.Expr
	outside bool
}

// MySQL system identifiers are ASCII. Unicode folding could misclassify a lookalike database.
func systemName(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] >= 128 {
			return ""
		}
	}
	return strings.ToUpper(name)
}

func metadataSource(stmt ast.Statement) *metadataQuery {
	s, ok := stmt.(*ast.Select)
	if !ok || s.With != nil || len(s.From) != 1 {
		return nil
	}
	source, ok := s.From[0].(*ast.AliasedTableExpr)
	if !ok {
		return nil
	}
	t, ok := source.Expr.(ast.TableName)
	if !ok || systemName(t.Qualifier.String()) != "INFORMATION_SCHEMA" {
		return nil
	}
	m := &metadataQuery{source: source, table: t}
	if s.Where != nil {
		m.where = s.Where.Expr
	}
	return m
}

func (m *metadataQuery) validate(p config.Profile, params []string) error {
	var columns []string
	switch systemName(m.table.Name.String()) {
	case "SCHEMATA":
		columns = []string{"SCHEMA_NAME"}
	case "TABLES", "COLUMNS", "STATISTICS", "PARTITIONS", "TABLE_CONSTRAINTS":
		columns = []string{"TABLE_SCHEMA"}
	case "CHECK_CONSTRAINTS":
		columns = []string{"CONSTRAINT_SCHEMA"}
	case "KEY_COLUMN_USAGE":
		columns = []string{"TABLE_SCHEMA", "REFERENCED_TABLE_SCHEMA"}
	case "REFERENTIAL_CONSTRAINTS":
		columns = []string{"CONSTRAINT_SCHEMA", "UNIQUE_CONSTRAINT_SCHEMA"}
	default:
		return denied
	}

	for _, col := range columns {
		if !m.bounded(m.where, col, p, params) {
			if m.outside {
				return denied
			}
			return &Rejection{"METADATA_SCOPE_REQUIRED", "Restrict " + col + " to authorized databases using " + col + " = DATABASE(), a string, a bound parameter or IN. Use a single information_schema table."}
		}
	}
	return nil
}

func scopeColumn(e ast.Expr, col string) bool {
	c, ok := e.(*ast.ColName)
	return ok && systemName(c.Name.String()) == col
}

func (m *metadataQuery) allowed(e ast.Expr, p config.Profile, params []string) bool {
	var value string
	switch x := e.(type) {
	case *ast.Argument:
		// Vitess numbers placeholders v1, v2 and so on in source order, independent of traversal order.
		i, err := strconv.Atoi(strings.TrimPrefix(x.Name, "v"))
		if err != nil || i < 1 || i > len(params) {
			return false
		}
		value = params[i-1]
	case *ast.Literal:
		if x.Type != ast.StrVal {
			return false
		}
		value = x.Val
	case *ast.FuncExpr:
		return x.Qualifier.IsEmpty() && systemName(x.Name.String()) == "DATABASE" && len(x.Exprs) == 0 && slices.Contains(p.Databases, p.Database)
	default:
		return false
	}
	if !slices.Contains(p.Databases, value) {
		m.outside = true
		return false
	}
	return true
}

// One side of AND can establish scope. Every branch of OR must establish it independently.
func (m *metadataQuery) bounded(e ast.Expr, col string, p config.Profile, params []string) bool {
	switch x := e.(type) {
	case *ast.AndExpr:
		return m.bounded(x.Left, col, p, params) || m.bounded(x.Right, col, p, params)
	case *ast.OrExpr:
		return m.bounded(x.Left, col, p, params) && m.bounded(x.Right, col, p, params)
	case *ast.ComparisonExpr:
		switch x.Operator {
		case ast.EqualOp:
			return scopeColumn(x.Left, col) && m.allowed(x.Right, p, params) || scopeColumn(x.Right, col) && m.allowed(x.Left, p, params)
		case ast.InOp:
			items, ok := x.Right.(ast.ValTuple)
			if !ok || len(items) == 0 || !scopeColumn(x.Left, col) {
				return false
			}
			for _, item := range items {
				if !m.allowed(item, p, params) {
					return false
				}
			}
			return true
		}
	case *ast.IsExpr:
		return col == "REFERENCED_TABLE_SCHEMA" && x.Right == ast.IsNullOp && scopeColumn(x.Left, col)
	}
	return false
}
