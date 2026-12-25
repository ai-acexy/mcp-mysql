package query

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	ast "vitess.io/vitess/go/vt/sqlparser"
)

type Plan uint8

const (
	invalidPlan Plan = iota
	Read
	Write
	DDL
)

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

// Reject only mode-independent errors early. The full AST covers comments, CTEs and compound permissions.
func CheckRequest(sql string, p config.Policy, hasRevision bool) error {
	if !validSQLText(sql) {
		return unsupported("Check SQL text length, UTF-8 encoding and NUL bytes.")
	}
	text := strings.TrimSpace(sql)
	end := strings.IndexAny(text, " \n\r\t")
	if end <= 0 || end > 8 {
		return nil
	}
	allow := p.Operations()
	op := strings.ToUpper(text[:end])
	switch op {
	case "SELECT", "SHOW", "EXPLAIN", "DESC", "DESCRIBE":
		if !allow.Select {
			return missing("SELECT")
		}
		return nil
	case "INSERT", "REPLACE":
		if !allow.Insert {
			return missing("INSERT")
		}
	case "DELETE":
		if !allow.Delete {
			return missing("DELETE")
		}
	case "UPDATE":
		if !allow.Update {
			return missing("UPDATE")
		}
	case "CREATE", "DROP", "ALTER", "TRUNCATE", "RENAME":
		if !allow.DDL {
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

// The parser holds fixed dialect settings. Each call gets its own tokenizer.
var parser, parserErr = ast.New(ast.Options{MySQLServerVersion: "8.4.0"})

func Authorize(sql, modes string, p config.Policy, params ...string) (Plan, error) {
	a := authorization{policy: p}
	input, markers, err := a.parserInput(sql, modes)
	if err != nil {
		return invalidPlan, unsupported(err.Error())
	}
	if parserErr != nil {
		return invalidPlan, unsupported("MCP SQL parser unavailable.")
	}
	stmt, err := parser.ParseStrictDDL(input)
	if err != nil {
		// Diagnostics can contain SQL, and normalized offsets may differ from the original.
		if pos, ok := err.(ast.PositionedErr); ok && input == sql && pos.Pos > 0 && pos.Pos <= len(sql)+1 {
			prefix := sql[:pos.Pos-1]
			return invalidPlan, unsupported(fmt.Sprintf("The MCP parser could not parse the statement at line %d, column %d.", 1+strings.Count(prefix, "\n"), len(prefix)-strings.LastIndexByte(prefix, '\n')))
		}
		return invalidPlan, unsupported("The MCP parser could not parse the statement in the session SQL mode.")
	}
	if markers != len(params) {
		return invalidPlan, &Rejection{"INVALID_PARAMS", "Supply one string parameter per placeholder in SQL order."}
	}
	switch stmt.(type) {
	case *ast.Select, *ast.Union:
		a.metadata = &metadataQuery{}
	}
	if err := a.statement(stmt); err != nil {
		return invalidPlan, err
	}
	if len(p.TablePermissions) > 0 {
		if err := a.tableStatement(stmt); err != nil {
			return invalidPlan, err
		}
	}
	if err := ast.Walk(a.visit, stmt); err != nil {
		return invalidPlan, err
	}
	if err := checkPermissions(a.need, p.Operations()); err != nil {
		return invalidPlan, err
	}
	if a.metadata != nil {
		if err := a.metadata.validate(p, params); err != nil {
			return invalidPlan, err
		}
	}
	return a.plan, nil
}

// The top-level statement determines execution. Combine permissions across all operations and read sources.
type authorization struct {
	policy      config.Policy
	ddlDatabase ast.IdentifierCS
	writeOnly   *ast.AliasedTableExpr
	ctes        []string
	quotedDual  bool
	metadata    *metadataQuery
	plan        Plan
	need        config.Permissions
}

func checkPermissions(need, allow config.Permissions) error {
	switch {
	case need.DDL && !allow.DDL:
		return missing("DDL")
	case need.Insert && !allow.Insert:
		return missing("INSERT")
	case need.Update && !allow.Update:
		return missing("UPDATE")
	case need.Delete && !allow.Delete:
		return missing("DELETE")
	case need.Select && !allow.Select:
		return missing("SELECT")
	}
	return nil
}

func (a *authorization) statement(stmt ast.Statement) error {
	switch n := stmt.(type) {
	case *ast.Select, *ast.Union, *ast.Show, *ast.ExplainTab:
		a.plan = Read
		a.need.Select = true
	case *ast.ExplainStmt:
		a.plan = Read
		if n.Type == ast.AnalyzeType {
			return denied
		}
		switch n.Statement.(type) {
		case *ast.Select, *ast.Union, *ast.Show:
			a.need.Select = true
		default:
			return unsupported("MCP does not support this EXPLAIN target.")
		}
	case *ast.Insert:
		a.plan = Write
		a.need.Insert = true
		a.need.Delete = n.Action == ast.ReplaceAct
		a.need.Update = len(n.OnDup) > 0
	case *ast.Update:
		a.plan = Write
		a.need.Update = true
		a.need.Select = len(n.TableExprs) > 1
	case *ast.Delete:
		a.plan = Write
		a.need.Delete = true
		a.need.Select = len(n.TableExprs) > 1 || len(n.Targets) > 0
	case ast.DDLStatement:
		a.plan = DDL
		a.need.DDL = true
		return a.ddl(n)
	default:
		return unsupported("MCP does not support this statement type.")
	}
	return nil
}

func (a *authorization) schema(db string) error {
	if db != "" && !slices.Contains(a.policy.Databases, db) {
		return denied
	}
	return nil
}

func (a *authorization) visit(node ast.SQLNode) (bool, error) {
	if a.metadata != nil {
		switch n := node.(type) {
		case *ast.Select:
			a.metadata.collect(n, a.implicitDual(n))
		case *ast.Union:
			a.metadata.restriction = "UNION is unsupported for metadata."
		case *ast.AliasedTableExpr:
			// 仅跳过已登记的元数据表节点，表达式、子查询和其他来源继续正常授权。
			if a.metadata.known[n] {
				return false, nil
			}
		}
	}
	if len(a.policy.TablePermissions) > 0 {
		if done, err := a.tableNode(node); done || err != nil {
			return false, err
		}
	}
	switch n := node.(type) {
	case *ast.ShowBasic:
		switch n.Command {
		case ast.Table, ast.TableStatus, ast.Column, ast.Index:
			return true, a.schema(n.DbName.String())
		default:
			return false, denied
		}
	case *ast.ShowCreate:
		if n.Command != ast.CreateTbl {
			return false, denied
		}
	case *ast.Show:
		switch n.Internal.(type) {
		case *ast.ShowBasic, *ast.ShowCreate:
		default:
			return false, denied
		}
	case *ast.Select:
		if n.Lock != ast.NoLock || n.Into != nil {
			return false, denied
		}
		a.need.Select = true
	case *ast.Union:
		if n.Lock != ast.NoLock || n.Into != nil {
			return false, denied
		}
		a.need.Select = true
	case *ast.JoinTableExpr:
		if a.plan == Write {
			a.need.Select = true
		}
	case ast.TableName:
		// Vitess uses TableName for table references, column qualifiers and wildcards.
		return true, a.schema(n.Qualifier.String())
	case *ast.FuncExpr:
		if !n.Qualifier.IsEmpty() || !safeFunction(n.Name.String()) {
			return false, &Rejection{"PERMISSION_DENIED", "Only approved built-in SQL functions without a database prefix are allowed."}
		}
	case *ast.Variable, *ast.AssignmentExpr, *ast.LockingFunc, *ast.GTIDFuncExpr, *ast.PerformanceSchemaFuncExpr, *ast.Nextval, *ast.SelectInto:
		return false, denied
	case *ast.JtColumnDefinition:
		// Vitess skips column definitions when walking table functions.
		if col := n.JtPath; col != nil {
			if err := ast.Walk(a.visit, col.Path, col.EmptyOnResponse, col.ErrorOnResponse); err != nil {
				return false, err
			}
		}
		if nested := n.JtNestedPath; nested != nil {
			if err := ast.Walk(a.visit, nested.Path); err != nil {
				return false, err
			}
			for _, col := range nested.Columns {
				if err := ast.Walk(a.visit, col); err != nil {
					return false, err
				}
			}
		}
	case *ast.AliasedTableExpr, *ast.DerivedTable, *ast.JSONTableExpr, *ast.ParenTableExpr, *ast.ValuesStatement:
		// 已知的容器节点，继续检查所有子节点。
	case ast.TableExpr, ast.TableStatement, ast.SimpleTableExpr:
		return false, unsupported("Unsupported table source.")
	default:
		if a.plan == DDL {
			return true, a.ddlNode(node)
		}
	}
	return true, nil
}

// Allow only reviewed built-ins. Treat schema-qualified calls as routines.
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
