package query

import (
	"slices"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	ast "vitess.io/vitess/go/vt/sqlparser"
)

func (a *authorization) table(t ast.TableName, need config.Permissions) error {
	db, name := t.Qualifier.String(), t.Name.String()
	if db == "" {
		db = a.policy.Database
	}
	if db == "" || name == "" || a.schema(db) != nil {
		return denied
	}
	if checkPermissions(need, a.policy.PermissionsFor(db, name)) != nil {
		return denied
	}
	return nil
}

func (a *authorization) tableStatement(stmt ast.Statement) error {
	switch n := stmt.(type) {
	case *ast.Insert:
		t, ok := n.Table.Expr.(ast.TableName)
		if !ok {
			return denied
		}
		a.writeOnly = n.Table
		return a.table(t, a.need)
	case *ast.Update:
		var targets []ast.TableName
		for _, expr := range n.Exprs {
			targets = append(targets, expr.Name.Qualifier)
		}
		return a.mutations(n.TableExprs, n.With, targets, config.Permissions{Update: true})
	case *ast.Delete:
		return a.mutations(n.TableExprs, n.With, n.Targets, config.Permissions{Delete: true})
	case *ast.CreateTable:
		a.ddlDatabase = n.Table.Qualifier
		need := a.need
		need.Select = false
		if err := a.table(n.Table, need); err != nil {
			return err
		}
		if n.OptLike != nil {
			return a.table(n.OptLike.LikeTable, config.Permissions{Select: true})
		}
	case *ast.AlterTable:
		a.ddlDatabase = n.Table.Qualifier
		return a.table(n.Table, a.need)
	case *ast.TruncateTable:
		return a.table(n.Table, a.need)
	case *ast.DropTable:
		for _, t := range n.FromTables {
			if err := a.table(t, a.need); err != nil {
				return err
			}
		}
	case *ast.RenameTable:
		for _, pair := range n.TablePairs {
			var prior config.Permissions
			for i, t := range []ast.TableName{pair.FromTable, pair.ToTable} {
				if err := a.table(t, a.need); err != nil {
					return err
				}
				db := t.Qualifier.String()
				if db == "" {
					db = a.policy.Database
				}
				ops := a.policy.PermissionsFor(db, t.Name.String())
				// 禁止通过改名将数据移入权限不同的名称。
				if i > 0 && prior != ops {
					return denied
				}
				prior = ops
			}
		}
	}
	return nil
}

// 仅在服务器忽略大小写时折叠 ASCII 引用。限定库名始终单独精确匹配。
func (a *authorization) referenceName(name string) string {
	if a.policy.FoldTableNames {
		if folded := systemName(name); folded != "" {
			return folded
		}
	}
	return name
}

// 只收集本层 FROM 的实体表。派生表和 CTE 的来源由各自的查询块检查。
func (a *authorization) mutations(from []ast.TableExpr, with *ast.With, targets []ast.TableName, need config.Permissions) error {
	refs := map[string]ast.TableName{}
	var single *ast.AliasedTableExpr
	if len(from) == 1 {
		single, _ = from[0].(*ast.AliasedTableExpr)
	}
	err := ast.Walk(func(node ast.SQLNode) (bool, error) {
		switch n := node.(type) {
		case ast.TableExprs, *ast.JoinTableExpr, *ast.ParenTableExpr:
			return true, nil
		case *ast.AliasedTableExpr:
			t, ok := n.Expr.(ast.TableName)
			if !ok {
				return false, nil
			}
			if with != nil && t.Qualifier.IsEmpty() {
				for _, cte := range with.CTEs {
					if a.referenceName(cte.ID.String()) == a.referenceName(t.Name.String()) {
						return false, nil
					}
				}
			}
			key := n.As.String()
			if key == "" {
				key = t.Name.String()
			}
			key = a.referenceName(key)
			if _, exists := refs[key]; exists {
				return false, unsupported("Use distinct aliases for mutation targets.")
			}
			refs[key] = t
		}
		return false, nil
	}, ast.TableExprs(from))
	if err != nil {
		return err
	}
	if single != nil && !a.need.Select {
		a.writeOnly = single
	}
	if len(targets) == 0 {
		targets = []ast.TableName{{}}
	}
	for _, target := range targets {
		name := target.Name.String()
		if name == "" && single != nil {
			name = single.As.String()
			if name == "" {
				if t, ok := single.Expr.(ast.TableName); ok {
					name = t.Name.String()
				}
			}
		}
		t, ok := refs[a.referenceName(name)]
		if !ok {
			return unsupported("Qualify each write target with an unambiguous base table or alias.")
		}
		db := t.Qualifier.String()
		if db == "" {
			db = a.policy.Database
		}
		if !target.Qualifier.IsEmpty() && target.Qualifier.String() != db {
			return denied
		}
		if err := a.table(t, need); err != nil {
			return err
		}
	}
	return nil
}

// CTE 仅对后续定义及本层查询可见。递归定义可引用自身，退出时恢复外层作用域。
func (a *authorization) scoped(with *ast.With, body ast.SQLNode) error {
	before := len(a.ctes)
	defer func() { a.ctes = a.ctes[:before] }()
	for _, cte := range with.CTEs {
		name := a.referenceName(cte.ID.String())
		if with.Recursive {
			a.ctes = append(a.ctes, name)
		}
		if err := ast.Walk(a.visit, cte.Subquery); err != nil {
			return err
		}
		if !with.Recursive {
			a.ctes = append(a.ctes, name)
		}
	}
	return ast.Walk(a.visit, body)
}

// Vitess 给无 FROM 的查询补出 DUAL。存在同名的引号引用时保守地按真实表处理。
func (a *authorization) implicitDual(s *ast.Select) bool {
	if a.quotedDual || len(s.From) != 1 {
		return false
	}
	src, ok := s.From[0].(*ast.AliasedTableExpr)
	return ok && src.As.IsEmpty() && src.Expr == ast.NewTableName("dual")
}

func (a *authorization) tableNode(node ast.SQLNode) (bool, error) {
	read := config.Permissions{Select: true}
	switch n := node.(type) {
	case *ast.Select:
		if a.implicitDual(n) {
			n.From = nil
		}
		if n.With != nil {
			body := *n
			body.With = nil
			return true, a.scoped(n.With, &body)
		}
	case *ast.Union:
		if n.With != nil {
			body := *n
			body.With = nil
			return true, a.scoped(n.With, &body)
		}
	case *ast.Update:
		if n.With != nil {
			body := *n
			body.With = nil
			return true, a.scoped(n.With, &body)
		}
	case *ast.Delete:
		if n.With != nil {
			body := *n
			body.With = nil
			return true, a.scoped(n.With, &body)
		}
	case *ast.AliasedTableExpr:
		if n == a.writeOnly {
			return false, nil
		}
		switch t := n.Expr.(type) {
		case ast.TableName:
			if t.Qualifier.IsEmpty() && slices.Contains(a.ctes, a.referenceName(t.Name.String())) {
				return false, nil
			}
			return false, a.table(t, read)
		case *ast.DerivedTable:
		default:
			return false, denied
		}
	case *ast.ExplainTab:
		return false, a.table(n.Table, read)
	case *ast.ShowCreate:
		return false, a.table(n.Op, read)
	case *ast.ShowBasic:
		// 表清单和状态沿用库级检查，继续遍历 WHERE 中的实际读来源。
		if n.Command == ast.Column || n.Command == ast.Index {
			t := n.Tbl
			if !n.DbName.IsEmpty() {
				if !t.Qualifier.IsEmpty() && n.DbName.String() != t.Qualifier.String() {
					return false, denied
				}
				t.Qualifier = n.DbName
			}
			return false, a.table(t, read)
		}
	case *ast.ReferenceDefinition:
		// 外键未限定父表库名时继承子表所在库，不能改变其他查询来源的默认库。
		parent := n.ReferencedTable
		if parent.Qualifier.IsEmpty() {
			parent.Qualifier = a.ddlDatabase
		}
		return false, a.table(parent, read)
	}
	return false, nil
}
