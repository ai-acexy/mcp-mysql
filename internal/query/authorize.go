package query

import (
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/mysql"
	driver "github.com/pingcap/tidb/pkg/parser/test_driver"
)

type Plan struct {
	Write, DDL bool
}

type Rejection struct{ Code, Hint string }

func (r *Rejection) Error() string { return r.Code + ": " + r.Hint }

var denied = &Rejection{"PERMISSION_DENIED", "Statement or object is outside the permitted scope. Check the cached profile scope and stop."}
var unsupported = &Rejection{"SQL_UNSUPPORTED", "Check SQL syntax and session mode."}
var RevisionRequired = &Rejection{"REVISION_REQUIRED", "Use the latest profile revision for writes and DDL."}

func missing(operation string) *Rejection {
	return &Rejection{"PERMISSION_DENIED", "This statement requires " + operation + " permission on the selected profile. Stop and report the missing permission."}
}

// 只提前拒绝不依赖会话模式的明确错误。注释、CTE、复合权限等仍由完整 AST 授权。
func CheckRequest(sql string, p config.Profile, hasRevision bool) error {
	if len(sql) == 0 || len(sql) > 64<<10 || !utf8.ValidString(sql) || strings.IndexByte(sql, 0) >= 0 {
		return unsupported
	}
	text := strings.TrimSpace(sql)
	end := strings.IndexAny(text, " \n\r\t")
	if end <= 0 || end > 8 {
		return nil
	}
	op := strings.ToUpper(text[:end])
	switch op {
	case "SELECT", "SHOW", "EXPLAIN", "DESC", "DESCRIBE":
		if !p.Allow.Select {
			return missing("SELECT")
		}
		return nil
	case "INSERT", "REPLACE":
		if !p.Allow.Insert {
			return missing("INSERT")
		}
	case "DELETE":
		if !p.Allow.Delete {
			return missing("DELETE")
		}
	case "UPDATE":
		if !p.Allow.Update {
			return missing("UPDATE")
		}
	case "CREATE", "DROP", "ALTER", "TRUNCATE":
		if !p.Allow.DDL {
			return missing("DDL")
		}
	default:
		return nil
	}
	if !hasRevision {
		return RevisionRequired
	}
	return nil
}

var parsers = sync.Pool{New: func() any { return parser.New() }}

func Check(sql, modes string) error {
	_, err := Authorize(sql, modes, config.Profile{Database: "default", Databases: []string{"default"}, Allow: config.Permissions{Select: true}})
	return err
}

func Authorize(sql, modes string, p config.Profile, params ...string) (Plan, error) {
	if err := preflight(sql, modes); err != nil {
		return Plan{}, &Rejection{"SQL_UNSUPPORTED", err.Error()}
	}
	mode, err := mysql.GetSQLMode(mysql.FormatSQLModeStr(modes))
	if err != nil {
		return Plan{}, unsupported
	}
	// 每次独占解析器，遍历完成后才重置并归还。
	parser := parsers.Get().(*parser.Parser)

	parser.SetSQLMode(mode)
	stmts, warnings, err := parser.ParseSQL(sql)
	if err != nil || len(stmts) != 1 || len(warnings) != 0 {
		return Plan{}, unsupported
	}
	// 大语句或解析错误不复用。清空 AST 引用和输入文本后再归还。
	if len(sql) <= 4096 {
		defer func() {
			clear(stmts)
			parser.Reset()
			_, _, _ = parser.ParseSQL("")
			parsers.Put(parser)
		}()
	}
	v := &visitor{profile: p, metadata: metadataSource(stmts[0])}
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

		for _, opt := range n.Options {
			switch opt.Tp {
			case ast.TableOptionEngine, ast.TableOptionCharset, ast.TableOptionCollate, ast.TableOptionComment:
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
			return Plan{}, missing(v.missing)
		}
		return Plan{}, denied
	}
	if v.markers != len(params) {
		return Plan{}, &Rejection{"INVALID_PARAMS", "Supply one string parameter per placeholder in SQL order."}
	}
	if v.metadata != nil {
		if err := v.metadata.validate(p, params); err != nil {
			return Plan{}, err
		}
	}
	if v.plan.Write && !v.hasTable {
		return Plan{}, denied
	}
	return v.plan, nil
}

type visitor struct {
	markers  int
	metadata *metadataQuery
	profile  config.Profile
	plan     Plan
	invalid  bool
	missing  string
	hasTable bool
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
	case ast.ShowTables, ast.ShowTableStatus, ast.ShowColumns, ast.ShowIndex, ast.ShowCreateTable:
	default:
		v.invalid = true
	}
	v.schema(n.DBName)

	if n.Table != nil {
		v.table(n.Table)
	}
}
func (v *visitor) table(t *ast.TableName) {
	v.schema(t.Schema.O)
	if v.plan.Write && (t.Schema.O != "" || !slices.Contains(v.ctes, t.Name.O)) {
		v.hasTable = true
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
		v.markers++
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
