package query

import (
	"slices"
	"strconv"
	"strings"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	ast "vitess.io/vitess/go/vt/sqlparser"
)

type metadataQuery struct {
	known       map[*ast.AliasedTableExpr]bool
	sources     []metadataSource
	restriction string
}

type metadataSource struct {
	table     string
	name      string
	filter    ast.Expr
	qualified bool
	outside   bool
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

// 每个 SELECT 只登记本层来源。子查询由通用遍历单独进入，不能借用外层的范围条件。
func (q *metadataQuery) collect(s *ast.Select, implicitDual bool) {
	if s.With != nil {
		q.restriction = "CTEs are unsupported for metadata."
	}
	if implicitDual {
		return
	}
	var filter ast.Expr
	if s.Where != nil {
		filter = s.Where.Expr
	}
	start := len(q.sources)
	for _, expr := range s.From {
		q.collectFrom(expr, filter, len(s.From) > 1)
	}
	if len(q.sources)-start > 1 {
		names := make(map[string]bool)
		for _, src := range q.sources[start:] {
			name := systemName(src.name)
			if name == "" || names[name] {
				q.restriction = "Use distinct ASCII aliases for metadata tables within each SELECT."
			}
			names[name] = true
		}
	}
}

func (q *metadataQuery) collectFrom(expr ast.TableExpr, filter ast.Expr, qualified bool) {
	switch n := expr.(type) {
	case *ast.JoinTableExpr:
		left, right := filter, filter
		if n.Condition != nil && n.Condition.On != nil {
			on := n.Condition.On
			if filter != nil {
				on = &ast.AndExpr{Left: filter, Right: on}
			}
			// 外连接保留侧即使不满足 ON 也会返回，不能用 ON 证明其范围。
			switch n.Join {
			case ast.NormalJoinType, ast.StraightJoinType:
				left, right = on, on
			case ast.LeftJoinType:
				right = on
			case ast.RightJoinType:
				left = on
			}
		}
		q.collectFrom(n.LeftExpr, left, true)
		q.collectFrom(n.RightExpr, right, true)
	case *ast.ParenTableExpr:
		for _, child := range n.Exprs {
			q.collectFrom(child, filter, qualified || len(n.Exprs) > 1)
		}
	case *ast.AliasedTableExpr:
		if _, ok := n.Expr.(*ast.DerivedTable); ok {
			return
		}
		t, ok := n.Expr.(ast.TableName)
		if !ok || systemName(t.Qualifier.String()) != "INFORMATION_SCHEMA" || len(n.Columns) != 0 {
			// CTE 的引用也是表节点，保留更具体的结构提示。
			if q.restriction == "" {
				q.restriction = "Do not mix information_schema with other sources."
			}
			return
		}
		name := n.As.String()
		if name == "" {
			name = t.Name.String()
		}
		if q.known == nil {
			q.known = make(map[*ast.AliasedTableExpr]bool)
		}
		q.known[n] = true
		q.sources = append(q.sources, metadataSource{table: systemName(t.Name.String()), name: name, filter: filter, qualified: qualified})
	default:
		q.restriction = "This metadata source is unsupported."
	}
}

func (q *metadataQuery) validate(p config.Policy, params []string) error {
	if len(q.sources) == 0 {
		return nil
	}
	var missingScope error
	for i := range q.sources {
		if err := q.sources[i].validate(p, params); err != nil {
			if err.Code != "METADATA_SCOPE_REQUIRED" {
				return err
			}
			if missingScope == nil {
				missingScope = err
			}
		}
	}
	if q.restriction != "" {
		return unsupported(q.restriction + " Split metadata reads into separate scoped SELECTs.")
	}
	return missingScope
}

func (m *metadataSource) validate(p config.Policy, params []string) *Rejection {
	var columns []string
	switch m.table {
	case "SCHEMATA":
		columns = []string{"SCHEMA_NAME"}
	case "TABLES", "VIEWS", "COLUMNS", "STATISTICS", "PARTITIONS", "TABLE_CONSTRAINTS":
		columns = []string{"TABLE_SCHEMA"}
	case "CHECK_CONSTRAINTS":
		columns = []string{"CONSTRAINT_SCHEMA"}
	case "KEY_COLUMN_USAGE":
		columns = []string{"TABLE_SCHEMA", "REFERENCED_TABLE_SCHEMA"}
	case "REFERENTIAL_CONSTRAINTS":
		columns = []string{"CONSTRAINT_SCHEMA", "UNIQUE_CONSTRAINT_SCHEMA"}
	default:
		return &Rejection{"PERMISSION_DENIED", "This information_schema table is not allowed. Stop and report the metadata table restriction."}
	}

	var missingScope *Rejection
	for _, col := range columns {
		m.outside = false
		if !m.bounded(m.filter, col, p, params) {
			if m.outside {
				return &Rejection{"PERMISSION_DENIED", "The metadata database filter is outside the permitted scope. Stop and check the cached profile databases and spelling."}
			}
			if missingScope == nil {
				missingScope = &Rejection{"METADATA_SCOPE_REQUIRED", "Scope information_schema." + m.table + " in its own SELECT. Filter " + col + " with = DATABASE() for the default database or use an authorized database name as a string literal or a bound value (= ?). Qualify each JOIN source separately and cover every OR branch in WHERE."}
			}
		}
	}
	return missingScope
}

func (m *metadataSource) scopeColumn(e ast.Expr, col string) bool {
	c, ok := e.(*ast.ColName)
	if !ok || systemName(c.Name.String()) != col || !c.Qualifier.Qualifier.IsEmpty() {
		return false
	}
	if c.Qualifier.Name.IsEmpty() {
		return !m.qualified
	}
	return c.Qualifier.Name.String() == m.name
}

func (m *metadataSource) allowed(e ast.Expr, p config.Policy, params []string) bool {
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
func (m *metadataSource) bounded(e ast.Expr, col string, p config.Policy, params []string) bool {
	switch x := e.(type) {
	case *ast.AndExpr:
		return m.bounded(x.Left, col, p, params) || m.bounded(x.Right, col, p, params)
	case *ast.OrExpr:
		left := m.bounded(x.Left, col, p, params)
		return m.bounded(x.Right, col, p, params) && left
	case *ast.ComparisonExpr:
		switch x.Operator {
		case ast.EqualOp:
			return m.scopeColumn(x.Left, col) && m.allowed(x.Right, p, params) || m.scopeColumn(x.Right, col) && m.allowed(x.Left, p, params)
		case ast.InOp:
			items, ok := x.Right.(ast.ValTuple)
			if !ok || len(items) == 0 || !m.scopeColumn(x.Left, col) {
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
		return col == "REFERENCED_TABLE_SCHEMA" && x.Right == ast.IsNullOp && m.scopeColumn(x.Left, col)
	}
	return false
}
