package query

import (
	"fmt"
	"slices"
	"strings"
	"sync"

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
var RevisionRequired = &Rejection{"REVISION_REQUIRED", "Use the latest profile revision for writes and DDL."}

func unsupported(hint string) *Rejection {
	return &Rejection{"SQL_UNSUPPORTED", hint}
}

func missing(operation string) *Rejection {
	return &Rejection{"PERMISSION_DENIED", "This statement requires " + operation + " permission on the selected profile. Stop and report the missing permission."}
}

// 只提前拒绝不依赖会话模式的明确错误。注释、CTE、复合权限等仍由完整 AST 授权。
func CheckRequest(sql string, p config.Profile, hasRevision bool) error {
	if !validSQLText(sql) {
		return unsupported("Check SQL text length, UTF-8 encoding and NUL bytes.")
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
		return Plan{}, unsupported(err.Error())
	}
	mode, err := mysql.GetSQLMode(mysql.FormatSQLModeStr(modes))
	if err != nil {
		return Plan{}, unsupported("The MCP parser does not support the session SQL mode.")
	}
	// 每次独占解析器，遍历完成后才重置并归还。
	parser := parsers.Get().(*parser.Parser)

	parser.SetSQLMode(mode)
	stmts, warnings, err := parser.ParseSQL(sql)
	// 解析器的诊断可能含 SQL 原文，只提取固定格式中的行列号。
	if err != nil {
		var line, column int
		if _, scanErr := fmt.Sscanf(err.Error(), "line %d column %d", &line, &column); scanErr == nil && line > 0 && column >= 0 {
			return Plan{}, unsupported(fmt.Sprintf("The MCP parser could not parse the statement at line %d, column %d.", line, column))
		}
		return Plan{}, unsupported("The MCP parser could not parse the statement in the session SQL mode.")
	}
	if len(stmts) != 1 {
		return Plan{}, unsupported("Supply exactly one SQL statement.")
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
	case *ast.SelectStmt, *ast.SetOprStmt, *ast.ShowStmt:
		// 顶层和嵌套查询在同一次遍历中校验。
	case *ast.ExplainStmt:
		v.require(!n.Analyze && !n.Explore)
		switch n.Stmt.(type) {
		case *ast.SelectStmt, *ast.SetOprStmt, *ast.ShowStmt:
		default:
			return Plan{}, unsupported("MCP does not support this EXPLAIN target.")
		}
	case *ast.InsertStmt:
		v.plan.Write = true
		v.permission(a.Insert, "INSERT")
		if n.IsReplace {
			v.permission(a.Delete, "DELETE")
		}
		if len(n.OnDuplicate) != 0 {
			v.permission(a.Update, "UPDATE")
		}
		if n.Select != nil {
			v.permission(a.Select, "SELECT")
		}
		v.require(len(n.Returning) == 0)
	case *ast.UpdateStmt:
		v.plan.Write = true
		v.permission(a.Update, "UPDATE")
		if n.MultipleTable {
			v.permission(a.Select, "SELECT")
		}
		v.require(len(n.Returning) == 0)
	case *ast.DeleteStmt:
		v.plan.Write = true
		v.permission(a.Delete, "DELETE")
		if n.IsMultiTable {
			v.permission(a.Select, "SELECT")
		}
		v.require(len(n.Returning) == 0)
	case ast.DDLNode:
		v.plan.DDL = true
		if !a.DDL {
			return Plan{}, missing("DDL")
		}
		ddl := ddlPolicy{warnings: warnings}
		if err := ddl.check(n); err != nil {
			return Plan{}, err
		}
		if ddl.needsDelete && !a.Delete {
			return Plan{}, missing("DELETE")
		}
		warnings = ddl.warnings
	default:
		return Plan{}, unsupported("MCP does not support this statement type.")
	}
	if len(warnings) != 0 {
		return Plan{}, unsupported("An MCP parser warning prevented execution. Check for unsupported syntax or options.")
	}
	_, ok := stmts[0].Accept(v)
	if v.rejection != nil {
		return Plan{}, v.rejection
	}
	if !ok {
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
	markers   int
	metadata  *metadataQuery
	profile   config.Profile
	plan      Plan
	rejection *Rejection
	hasTable  bool
	ctes      []string
	scopes    []int
}

func (v *visitor) permission(allowed bool, operation string) {
	if !allowed && v.rejection == nil {
		v.rejection = missing(operation)
	}
}

func (v *visitor) require(ok bool) {
	if !ok && v.rejection == nil {
		v.rejection = denied
	}
}

func (v *visitor) schema(db string) { v.require(db == "" || slices.Contains(v.profile.Databases, db)) }

func (v *visitor) table(t *ast.TableName) {
	v.schema(t.Schema.O)
	if v.plan.Write && (t.Schema.O != "" || !slices.Contains(v.ctes, t.Name.O)) {
		v.hasTable = true
	}
}

// 只接受已审查的内置函数；带库前缀的函数一律按例程处理。
func safeFunction(name string) bool {
	switch systemName(name) {
	case "DATABASE", "VALUES", "COUNT", "SUM", "MIN", "MAX", "AVG", "GROUP_CONCAT",
		"COALESCE", "IF", "IFNULL", "NULLIF", "GREATEST", "LEAST", "ISNULL":
		return true
	case "ABS", "CEIL", "CEILING", "FLOOR", "ROUND", "MOD", "POWER", "POW", "SQRT", "TRUNCATE", "SIGN", "RAND",
		"ACOS", "ASIN", "ATAN", "ATAN2", "COS", "COT", "SIN", "TAN", "PI", "DEGREES", "RADIANS",
		"EXP", "LN", "LOG", "LOG2", "LOG10", "CONV", "BIT_COUNT":
		return true
	case "CONCAT", "CONCAT_WS", "CHAR_LENGTH", "CHARACTER_LENGTH", "LENGTH", "OCTET_LENGTH", "BIT_LENGTH",
		"LOWER", "UPPER", "LCASE", "UCASE", "LEFT", "RIGHT", "SUBSTRING", "SUBSTR", "SUBSTRING_INDEX",
		"TRIM", "LTRIM", "RTRIM", "REPLACE", "REVERSE", "LOCATE", "INSTR", "HEX", "UNHEX", "FORMAT",
		"LPAD", "RPAD", "REPEAT", "FIND_IN_SET", "FIELD", "ASCII", "ORD", "STRCMP",
		"REGEXP_LIKE", "REGEXP_INSTR", "REGEXP_REPLACE", "REGEXP_SUBSTR":
		return true
	case "UUID", "UUID_TO_BIN", "BIN_TO_UUID", "IS_UUID", "MD5", "SHA", "SHA1", "SHA2", "CRC32", "TO_BASE64", "FROM_BASE64":
		return true
	case "NOW", "CURRENT_TIMESTAMP", "CURRENT_DATE", "CURRENT_TIME", "CURDATE", "CURTIME", "DATE", "TIME",
		"YEAR", "MONTH", "DAY", "HOUR", "MINUTE", "SECOND", "MICROSECOND", "DATE_FORMAT", "TIME_FORMAT",
		"DATE_ADD", "DATE_SUB", "DATEDIFF", "TIMESTAMPDIFF", "UNIX_TIMESTAMP", "FROM_UNIXTIME",
		"CONVERT_TZ", "WEEK", "WEEKDAY", "WEEKOFYEAR", "YEARWEEK", "LAST_DAY", "DAYOFWEEK", "DAYOFYEAR",
		"DAYOFMONTH", "QUARTER", "STR_TO_DATE", "TIMESTAMP", "TIMESTAMPADD", "TIMEDIFF", "UTC_DATE", "UTC_TIME", "UTC_TIMESTAMP":
		return true
	case "JSON_EXTRACT", "JSON_UNQUOTE", "JSON_OBJECT", "JSON_ARRAY", "JSON_LENGTH", "JSON_CONTAINS",
		"JSON_VALID", "JSON_SET", "JSON_TYPE", "JSON_KEYS", "JSON_ARRAYAGG", "JSON_OBJECTAGG",
		"JSON_CONTAINS_PATH", "JSON_SEARCH", "JSON_REMOVE", "JSON_REPLACE", "JSON_INSERT", "JSON_MERGE_PATCH",
		"JSON_PRETTY", "JSON_QUOTE", "JSON_DEPTH", "JSON_ARRAY_APPEND", "JSON_ARRAY_INSERT":
		return true
	}
	return false
}

func (v *visitor) Enter(node ast.Node) (ast.Node, bool) {
	switch n := node.(type) {
	case *ast.ShowStmt:
		v.permission(v.profile.Allow.Select, "SELECT")
		switch n.Tp {
		case ast.ShowTables, ast.ShowTableStatus, ast.ShowColumns, ast.ShowIndex, ast.ShowCreateTable:
			// 表名、过滤条件和参数由同一次遍历检查。
			v.schema(n.DBName)
		default:
			v.require(false)
		}
	case *ast.SelectStmt:
		v.permission(v.profile.Allow.Select, "SELECT")
		v.require(v.metadata == nil || len(v.scopes) == 0)
		v.require(n.LockInfo == nil && n.SelectIntoOpt == nil && len(n.TableHints) == 0)
		v.scopes = append(v.scopes, len(v.ctes))
	case *ast.SetOprStmt:
		v.permission(v.profile.Allow.Select, "SELECT")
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
		if n.Schema.O != "" || !safeFunction(n.FnName.O) {
			v.rejection = &Rejection{"PERMISSION_DENIED", "Only approved built-in SQL functions without a database prefix are allowed."}
		}
	case *ast.VariableExpr, *ast.ReferenceDef, *ast.TableOptimizerHint:
		v.require(false)
	case *ast.ColumnDef:
		for _, opt := range n.Options {
			v.require(opt.Refer == nil && opt.Tp != ast.ColumnOptionReference)
		}
	case *ast.Constraint:
		v.require(n.Refer == nil && n.Tp != ast.ConstraintForeignKey && n.Tp != ast.ConstraintVector && n.Tp != ast.ConstraintColumnar)
	case *ast.IndexOption:
		v.require(n.FullTextParser == nil && n.ParserName.O == "" && n.SecondaryEngineAttr == "" && n.SplitOpt == nil && n.Condition == nil)
	case *ast.Join:
		if v.plan.Write && n.Right != nil {
			v.permission(v.profile.Allow.Select, "SELECT")
		}
	}
	return node, v.rejection != nil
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
	return node, v.rejection == nil
}
