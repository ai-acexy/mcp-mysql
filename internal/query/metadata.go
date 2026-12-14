package query

import (
	"errors"
	"slices"
	"strings"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	driver "github.com/pingcap/tidb/pkg/parser/test_driver"
)

// 只给最外层单表 SELECT 的这一个节点豁免普通业务表检查。
type metadataQuery struct {
	table   *ast.TableName
	where   ast.ExprNode
	offsets []int
	outside bool
}

// MySQL 系统标识符均为 ASCII，避免 Unicode 折叠把同形业务库当成系统库。
func systemName(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] >= 128 {
			return ""
		}
	}
	return strings.ToUpper(name)
}

func metadataSource(stmt ast.StmtNode) *metadataQuery {
	s, ok := stmt.(*ast.SelectStmt)
	if !ok || s.With != nil || s.From == nil || s.From.TableRefs == nil || s.From.TableRefs.Right != nil {
		return nil
	}
	source, ok := s.From.TableRefs.Left.(*ast.TableSource)
	if !ok {
		return nil
	}
	t, ok := source.Source.(*ast.TableName)
	if !ok || systemName(t.Schema.O) != "INFORMATION_SCHEMA" {
		return nil
	}
	return &metadataQuery{table: t, where: s.Where}
}

func (m *metadataQuery) validate(p config.Profile, params []string) error {
	var columns []string
	switch systemName(m.table.Name.O) {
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
	// AST 遍历顺序不保证与占位符在原文中的顺序一致。
	slices.Sort(m.offsets)
	if len(m.offsets) != len(params) {
		return errors.New("INVALID_PARAMS: supply one string parameter per placeholder in SQL order.")
	}
	for _, col := range columns {
		if !m.bounded(m.where, col, p, params) {
			if m.outside {
				return denied
			}
			return errors.New("METADATA_SCOPE_REQUIRED: restrict " + col + " to authorized databases using " + col + " = DATABASE(), a string, a bound parameter or IN. Use a single information_schema table.")
		}
	}
	return nil
}

func unwrap(e ast.ExprNode) ast.ExprNode {
	for {
		p, ok := e.(*ast.ParenthesesExpr)
		if !ok {
			return e
		}
		e = p.Expr
	}
}

func scopeColumn(e ast.ExprNode, col string) bool {
	c, ok := unwrap(e).(*ast.ColumnNameExpr)
	return ok && systemName(c.Name.Name.O) == col
}

func (m *metadataQuery) allowed(e ast.ExprNode, p config.Profile, params []string) bool {
	var value string
	switch x := unwrap(e).(type) {
	case *driver.ParamMarkerExpr:
		i, ok := slices.BinarySearch(m.offsets, x.Offset)
		if !ok {
			return false
		}
		value = params[i]
	case ast.ValueExpr:
		s, ok := x.GetValue().(string)
		if !ok {
			return false
		}
		value = s
	case *ast.FuncCallExpr:
		return x.Schema.O == "" && systemName(x.FnName.O) == "DATABASE" && len(x.Args) == 0 && slices.Contains(p.Databases, p.Database)
	default:
		return false
	}
	if !slices.Contains(p.Databases, value) {
		m.outside = true
		return false
	}
	return true
}

// AND 至少一个分支提供边界，OR 的每条路径都必须独立证明边界。
func (m *metadataQuery) bounded(e ast.ExprNode, col string, p config.Profile, params []string) bool {
	switch x := unwrap(e).(type) {
	case *ast.BinaryOperationExpr:
		switch x.Op {
		case opcode.LogicAnd:
			return m.bounded(x.L, col, p, params) || m.bounded(x.R, col, p, params)
		case opcode.LogicOr:
			return m.bounded(x.L, col, p, params) && m.bounded(x.R, col, p, params)
		case opcode.EQ:
			return scopeColumn(x.L, col) && m.allowed(x.R, p, params) || scopeColumn(x.R, col) && m.allowed(x.L, p, params)
		}
	case *ast.PatternInExpr:
		if x.Not || x.Sel != nil || len(x.List) == 0 || !scopeColumn(x.Expr, col) {
			return false
		}
		for _, item := range x.List {
			if !m.allowed(item, p, params) {
				return false
			}
		}
		return true
	case *ast.IsNullExpr:
		return col == "REFERENCED_TABLE_SCHEMA" && !x.Not && scopeColumn(x.Expr, col)
	}
	return false
}
