package query

import (
	"errors"
	"slices"
	"strings"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/mysql"
	driver "github.com/pingcap/tidb/pkg/parser/test_driver"
)

type Object struct{ Database, Table string }
type Plan struct {
	Write, DDL bool
	Tables     []Object
}

var denied = errors.New("PERMISSION_DENIED: statement or object is outside the permitted scope. Check list_database_profiles for allowed databases and operations.")
var unsupported = errors.New("unsupported SQL syntax or session mode")

func Check(sql, modes string) error {
	_, err := Authorize(sql, modes, config.Profile{Database: "default", Databases: []string{"default"}, Allow: config.Permissions{Select: true}})
	return err
}

func Authorize(sql, modes string, p config.Profile, params ...string) (Plan, error) {
	if err := preflight(sql, modes); err != nil {
		return Plan{}, err
	}
	mode, err := mysql.GetSQLMode(mysql.FormatSQLModeStr(modes))
	if err != nil {
		return Plan{}, unsupported
	}
	parser := parser.New()
	parser.SetSQLMode(mode)
	stmts, warnings, err := parser.ParseSQL(sql)
	if err != nil || len(stmts) != 1 || len(warnings) != 0 {
		return Plan{}, unsupported
	}
	v := &visitor{profile: p, db: p.Database, metadata: metadataSource(stmts[0])}
	a := p.Allow
	switch n := stmts[0].(type) {
	case *ast.SelectStmt, *ast.SetOprStmt:
		v.require(v.permitted(a.Select, "SELECT"))
	case *ast.ExplainStmt:
		v.require(v.permitted(a.Select, "SELECT") && !n.Analyze && !n.Explore)
		switch sub := n.Stmt.(type) {
		case *ast.SelectStmt, *ast.SetOprStmt:
		case *ast.ShowStmt:
			v.show(sub)
		default:
			return Plan{}, unsupported
		}
	case *ast.ShowStmt:
		v.show(n)
	case *ast.InsertStmt:
		v.plan.Write = true
		v.require(v.permitted(a.Insert, "INSERT") &&
			(!n.IsReplace || v.permitted(a.Delete, "DELETE")) &&
			(len(n.OnDuplicate) == 0 || v.permitted(a.Update, "UPDATE")) &&
			(n.Select == nil || v.permitted(a.Select, "SELECT")) &&
			len(n.Returning) == 0)
	case *ast.UpdateStmt:
		v.plan.Write = true
		v.require(v.permitted(a.Update, "UPDATE") && (!n.MultipleTable || v.permitted(a.Select, "SELECT")) && len(n.Returning) == 0)
	case *ast.DeleteStmt:
		v.plan.Write = true
		v.require(v.permitted(a.Delete, "DELETE") && (!n.IsMultiTable || v.permitted(a.Select, "SELECT")) && len(n.Returning) == 0)
	case *ast.CreateTableStmt:
		v.plan.DDL = true
		v.require(v.permitted(a.DDL, "DDL") && n.TemporaryKeyword == ast.TemporaryNone && n.ReferTable == nil && n.Select == nil && n.Partition == nil)
		v.creating = n.Table
		for _, opt := range n.Options {
			switch opt.Tp {
			case ast.TableOptionEngine:
				v.require(strings.EqualFold(opt.StrValue, "innodb"))
			case ast.TableOptionCharset, ast.TableOptionCollate, ast.TableOptionComment:
			default:
				return Plan{}, unsupported
			}
		}
	case *ast.DropTableStmt:
		v.plan.DDL = true
		v.require(v.permitted(a.DDL, "DDL") && v.permitted(a.Delete, "DELETE") && !n.IsView && n.TemporaryKeyword == ast.TemporaryNone)
	case *ast.TruncateTableStmt:
		v.plan.DDL = true
		v.require(v.permitted(a.DDL, "DDL") && v.permitted(a.Delete, "DELETE"))
	case *ast.CreateIndexStmt, *ast.DropIndexStmt:
		v.plan.DDL = true
		v.require(v.permitted(a.DDL, "DDL"))
	case *ast.AlterTableStmt:
		v.plan.DDL = true
		v.require(v.permitted(a.DDL, "DDL") && len(n.Specs) > 0)
		for _, spec := range n.Specs {
			switch spec.Tp {
			case ast.AlterTableAddColumns, ast.AlterTableDropIndex:
			case ast.AlterTableDropColumn:
				v.require(v.permitted(a.Delete, "DELETE"))
			default:
				return Plan{}, unsupported
			}
		}
	default:
		return Plan{}, unsupported
	}
	if _, ok := stmts[0].Accept(v); !ok || v.invalid {
		if v.missing != "" {
			return Plan{}, errors.New("PERMISSION_DENIED: this statement requires " + v.missing + " permission on the selected profile. Call list_database_profiles to review permissions.")
		}
		return Plan{}, denied
	}
	if v.metadata != nil {
		if err := v.metadata.validate(p, params); err != nil {
			return Plan{}, err
		}
	}
	if v.plan.Write && len(v.plan.Tables) == 0 {
		return Plan{}, denied
	}
	return v.plan, nil
}

type visitor struct {
	metadata *metadataQuery
	profile  config.Profile
	plan     Plan
	invalid  bool
	missing  string
	db       string
	creating *ast.TableName
	ctes     []string
	scopes   []int
}

func (v *visitor) permitted(allowed bool, operation string) bool {
	if !allowed && v.missing == "" {
		v.missing = operation
	}
	return allowed
}

func (v *visitor) require(ok bool) {
	if !ok {
		v.invalid = true
	}
}
func (v *visitor) schema(db string) { v.require(db == "" || slices.Contains(v.profile.Databases, db)) }
func (v *visitor) show(n *ast.ShowStmt) {
	v.require(v.permitted(v.profile.Allow.Select, "SELECT") && n.Where == nil)
	switch n.Tp {
	case ast.ShowTables, ast.ShowTableStatus, ast.ShowColumns, ast.ShowIndex:
	default:
		v.invalid = true
	}
	v.schema(n.DBName)
	if n.DBName != "" {
		v.db = n.DBName
	}
	if n.Table != nil {
		v.table(n.Table)
	}
}
func (v *visitor) table(t *ast.TableName) {
	db := t.Schema.O
	v.schema(db)
	if db == "" {
		if slices.Contains(v.ctes, t.Name.O) {
			return
		}
		db = v.db
	}
	if t == v.creating {
		return
	}
	obj := Object{db, t.Name.O}
	if !slices.Contains(v.plan.Tables, obj) {
		v.plan.Tables = append(v.plan.Tables, obj)
	}
}

// 只接受已审查的内置函数；带库前缀的函数一律按例程处理。
func safeFunction(name string) bool {
	switch strings.ToUpper(name) {
	case "ABS", "CEIL", "CEILING", "FLOOR", "ROUND", "MOD", "POWER", "SQRT", "TRUNCATE", "SIGN", "RAND",
		"COALESCE", "IF", "IFNULL", "NULLIF", "GREATEST", "LEAST", "ISNULL",
		"CONCAT", "CONCAT_WS", "CHAR_LENGTH", "LENGTH", "LOWER", "UPPER", "LEFT", "RIGHT", "SUBSTRING", "SUBSTR", "TRIM", "LTRIM", "RTRIM", "REPLACE", "REVERSE", "LOCATE", "INSTR", "HEX", "UNHEX", "FORMAT",
		"NOW", "CURRENT_TIMESTAMP", "CURRENT_DATE", "CURRENT_TIME", "CURDATE", "CURTIME", "DATE", "TIME", "YEAR", "MONTH", "DAY", "HOUR", "MINUTE", "SECOND", "DATE_FORMAT", "DATE_ADD", "DATE_SUB", "DATEDIFF", "TIMESTAMPDIFF", "UNIX_TIMESTAMP", "FROM_UNIXTIME",
		"JSON_EXTRACT", "JSON_UNQUOTE", "JSON_OBJECT", "JSON_ARRAY", "JSON_LENGTH", "JSON_CONTAINS", "JSON_VALID", "JSON_SET", "JSON_TYPE", "JSON_KEYS", "DATABASE", "VALUES", "COUNT", "SUM", "MIN", "MAX", "AVG", "GROUP_CONCAT":
		return true
	}
	return false
}

func (v *visitor) Enter(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.SelectStmt:
		v.require(v.metadata == nil || len(v.scopes) == 0)
		v.require(v.permitted(v.profile.Allow.Select, "SELECT") && n.LockInfo == nil && n.SelectIntoOpt == nil && len(n.TableHints) == 0)
		v.scopes = append(v.scopes, len(v.ctes))
	case *ast.SetOprStmt:
		v.require(v.permitted(v.profile.Allow.Select, "SELECT"))
		v.scopes = append(v.scopes, len(v.ctes))
	case *ast.CommonTableExpression:
		if n.IsRecursive {
			v.ctes = append(v.ctes, n.Name.O)
		}
	case *driver.ParamMarkerExpr:
		if v.metadata != nil {
			v.metadata.offsets = append(v.metadata.offsets, n.Offset)
		}
	case *ast.TableName:
		if v.metadata == nil {
			v.table(n)
		} else {
			v.require(n == v.metadata.table)
		}
	case *ast.ColumnName:
		v.schema(n.Schema.O)
	case *ast.WildCardField:
		v.schema(n.Schema.O)
	case *ast.FuncCallExpr:
		v.require(n.Schema.O == "" && safeFunction(n.FnName.O))
	case *ast.VariableExpr, *ast.ReferenceDef, *ast.TableOptimizerHint:
		v.invalid = true
	case *ast.ColumnDef:
		for _, opt := range n.Options {
			v.require(opt.Refer == nil && opt.Tp != ast.ColumnOptionReference)
		}
	case *ast.Constraint:
		v.require(n.Refer == nil)
	case *ast.Join:
		if v.plan.Write && n.Right != nil {
			v.require(v.permitted(v.profile.Allow.Select, "SELECT"))
		}
	}
	return node, v.invalid
}
func (v *visitor) Leave(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.CommonTableExpression:
		if !n.IsRecursive {
			v.ctes = append(v.ctes, n.Name.O)
		}
	case *ast.SelectStmt, *ast.SetOprStmt:
		if len(v.scopes) == 0 {
			return node, false
		}
		last := len(v.scopes) - 1
		v.ctes = v.ctes[:v.scopes[last]]
		v.scopes = v.scopes[:last]
	}
	return node, !v.invalid
}
