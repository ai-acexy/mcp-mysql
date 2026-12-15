package query

import (
	"fmt"
	"strings"

	"github.com/pingcap/tidb/pkg/parser/ast"
)

// 同一条 DDL 的所有子操作共用权限要求。库名、表达式和参数由后续遍历统一校验。
type ddlPolicy struct {
	needsDelete bool
	warnings    []error
}

func (d *ddlPolicy) check(stmt ast.DDLNode) error {
	switch n := stmt.(type) {
	case *ast.CreateTableStmt:
		if n.TemporaryKeyword != ast.TemporaryNone || n.ReferTable != nil || n.Select != nil || n.Partition != nil {
			return unsupported("MCP supports ordinary CREATE TABLE without TEMPORARY, LIKE, SELECT or partitioning.")
		}
		return d.tableOptions(n.Options, false)
	case *ast.AlterTableStmt:
		if len(n.Specs) == 0 {
			return unsupported("Supply an ALTER TABLE operation.")
		}
		for i, spec := range n.Specs {
			switch spec.Tp {
			case ast.AlterTableAddColumns, ast.AlterTableAddConstraint, ast.AlterTableAlterColumn,
				ast.AlterTableRenameColumn, ast.AlterTableRenameIndex, ast.AlterTableIndexInvisible,
				ast.AlterTableDropIndex, ast.AlterTableDropPrimaryKey, ast.AlterTableAlterCheck,
				ast.AlterTableDropCheck, ast.AlterTableAlgorithm, ast.AlterTableLock:
			case ast.AlterTableDropColumn, ast.AlterTableModifyColumn, ast.AlterTableChangeColumn:
				// 不额外查询原列定义，按可能缩窄类型或移除数据处理。
				d.needsDelete = true
			case ast.AlterTableOption:
				if err := d.tableOptions(spec.Options, true); err != nil {
					return err
				}
			default:
				return unsupported(fmt.Sprintf("MCP does not support ALTER TABLE operation #%d.", i+1))
			}
		}
	case *ast.DropTableStmt:
		if n.IsView || n.TemporaryKeyword != ast.TemporaryNone {
			return unsupported("MCP only supports dropping ordinary tables.")
		}
		d.needsDelete = true
	case *ast.TruncateTableStmt:
		d.needsDelete = true
	case *ast.CreateIndexStmt:
		if n.KeyType == ast.IndexKeyTypeVector || n.KeyType == ast.IndexKeyTypeColumnar {
			return unsupported("MCP does not support this index type.")
		}
	case *ast.DropIndexStmt:
	default:
		return unsupported("MCP does not support this DDL statement.")
	}
	return nil
}

func (d *ddlPolicy) tableOptions(options []*ast.TableOption, alter bool) error {
	for i, opt := range options {
		switch opt.Tp {
		case ast.TableOptionComment, ast.TableOptionCollate, ast.TableOptionRowFormat,
			ast.TableOptionAvgRowLength, ast.TableOptionMinRows, ast.TableOptionMaxRows,
			ast.TableOptionCheckSum, ast.TableOptionKeyBlockSize, ast.TableOptionCompression,
			ast.TableOptionDelayKeyWrite, ast.TableOptionPackKeys, ast.TableOptionStatsPersistent:
			// 仅作用于当前表的普通属性，保留原值交给 MySQL 判断。
		case ast.TableOptionEngine:
			switch systemName(opt.StrValue) {
			case "INNODB", "MYISAM", "MEMORY", "CSV", "ARCHIVE":
			default:
				return unsupported("MCP requires a supported local storage engine in ENGINE.")
			}
			if alter {
				d.needsDelete = true
			}
		case ast.TableOptionCharset:
			if opt.UintValue == ast.TableOptionCharsetWithConvertTo {
				d.needsDelete = true
			}
		case ast.TableOptionAutoIncrement:
			// TiDB 的 FORCE 扩展与普通自增起始值共用同一节点。
			if opt.BoolValue {
				return unsupported("MCP does not support FORCE AUTO_INCREMENT.")
			}
		case ast.TableOptionStatsAutoRecalc:
			d.consumeStatsWarning("STATS_AUTO_RECALC")
		case ast.TableOptionStatsSamplePages:
			d.consumeStatsWarning("STATS_SAMPLE_PAGES")
		default:
			statement := "CREATE TABLE"
			if alter {
				statement = "ALTER TABLE"
			}
			name := map[ast.TableOptionType]string{
				ast.TableOptionConnection: "CONNECTION", ast.TableOptionTablespace: "TABLESPACE",
				ast.TableOptionDataDirectory: "DATA DIRECTORY", ast.TableOptionIndexDirectory: "INDEX DIRECTORY",
				ast.TableOptionUnion: "UNION", ast.TableOptionPassword: "PASSWORD",
			}[opt.Tp]
			if name != "" {
				name = " (" + name + ")"
			}
			return unsupported(fmt.Sprintf("MCP does not support %s option #%d%s.", statement, i+1, name))
		}
	}
	return nil
}

// 这些告警没有独立错误码。仅按对应节点逐条核对解析器的固定后缀，不能匹配含有 SQL 原文的前缀。
func (d *ddlPolicy) consumeStatsWarning(option string) {
	if len(d.warnings) != 0 && strings.HasSuffix(d.warnings[0].Error(), `"The `+option+" is parsed but ignored by all storage engines. ") {
		d.warnings = d.warnings[1:]
	}
}
