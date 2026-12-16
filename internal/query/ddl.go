package query

import (
	"fmt"

	ast "vitess.io/vitess/go/vt/sqlparser"
)

// Require extra permissions only for changes that affect scope or operations. MySQL validates types, lengths and values.
func (a *authorization) ddl(stmt ast.DDLStatement) error {
	if !stmt.IsFullyParsed() || stmt.IsTemporary() {
		return unsupported("MCP requires a fully parsed, non-temporary table operation.")
	}
	switch n := stmt.(type) {
	case *ast.CreateTable:
		if n.OptLike != nil {
			a.need.Select = true
		}
		if n.Select != nil {
			a.need.Select = true
			a.need.Insert = true
			a.need.Delete = n.IgnoreOrReplace == ast.ReplaceType
		}
		if n.TableSpec != nil {
			return a.tableOptions(n.TableSpec.Options, false)
		}
	case *ast.AlterTable:
		if n.PartitionSpec != nil || n.PartitionOption != nil || len(n.AlterOptions) == 0 {
			return unsupported("Unsupported ALTER TABLE partition or operation.")
		}
		for i, opt := range n.AlterOptions {
			switch x := opt.(type) {
			case *ast.AddColumns, *ast.AddConstraintDefinition, *ast.AddIndexDefinition, *ast.AlterColumn, *ast.AlterCheck, *ast.AlterIndex, *ast.DropKey, *ast.RenameColumn, *ast.RenameIndex, ast.AlgorithmValue, *ast.LockOption:
			case *ast.DropColumn, *ast.ModifyColumn, *ast.ChangeColumn, *ast.AlterCharset:
				a.need.Delete = true
			case ast.TableOptions:
				if err := a.tableOptions(x, true); err != nil {
					return err
				}
			default:
				return unsupported(fmt.Sprintf("MCP does not support ALTER TABLE operation #%d.", i+1))
			}
		}
	case *ast.DropTable, *ast.TruncateTable:
		a.need.Delete = true
	case *ast.RenameTable:
		// Vitess skips TablePairs. Check both sides of every rename.
		for _, pair := range n.TablePairs {
			if err := a.schema(pair.FromTable.Qualifier.String()); err != nil {
				return err
			}
			if err := a.schema(pair.ToTable.Qualifier.String()); err != nil {
				return err
			}
		}
	default:
		return unsupported("MCP does not support this DDL statement.")
	}
	return nil
}

func localEngine(name string) bool {
	switch systemName(name) {
	case "INNODB", "MYISAM", "MEMORY", "CSV", "ARCHIVE":
		return true
	}
	return false
}

func (a *authorization) tableOptions(options ast.TableOptions, alter bool) error {
	for i, opt := range options {
		name := systemName(opt.Name)
		switch name {
		case "AUTO_INCREMENT", "AVG_ROW_LENGTH", "CHARSET", "COLLATE", "CHECKSUM", "COMMENT", "COMPRESSION",
			"DELAY_KEY_WRITE", "KEY_BLOCK_SIZE", "MAX_ROWS", "MIN_ROWS", "PACK_KEYS", "ROW_FORMAT",
			"STATS_AUTO_RECALC", "STATS_PERSISTENT", "STATS_SAMPLE_PAGES", "AUTOEXTEND_SIZE", "ENCRYPTION":
		case "ENGINE":
			if !localEngine(opt.String) {
				return unsupported("MCP requires a supported local storage engine in ENGINE.")
			}
			if alter {
				a.need.Delete = true
			}
		default:
			op := "CREATE TABLE"
			if alter {
				op = "ALTER TABLE"
			}
			// Keep user-supplied option names and values out of diagnostics.
			switch name {
			case "CONNECTION", "TABLESPACE", "DATA DIRECTORY", "INDEX DIRECTORY", "UNION", "PASSWORD":
				name = " (" + name + ")"
			default:
				name = ""
			}
			return unsupported(fmt.Sprintf("MCP does not support %s option #%d%s.", op, i+1, name))
		}
	}
	return nil
}

// Vitess skips column options and index expressions during the default walk.
func (a *authorization) ddlNode(node ast.SQLNode) error {
	switch x := node.(type) {
	case *ast.ColumnType:
		o := x.Options
		if o == nil {
			return nil
		}
		if o.EngineAttribute != nil || o.SecondaryEngineAttribute != nil {
			return denied
		}
		return ast.Walk(a.visit, o.Default, o.OnUpdate, o.As, o.Reference)
	case *ast.IndexDefinition:
		for _, opt := range x.Options {
			switch systemName(opt.Name) {
			case "WITH PARSER", "ENGINE_ATTRIBUTE", "SECONDARY_ENGINE_ATTRIBUTE":
				return denied
			}
		}
		for _, col := range x.Columns {
			if col.Expression != nil {
				if err := ast.Walk(a.visit, col.Expression); err != nil {
					return err
				}
			}
		}
	case *ast.PartitionDefinitionOptions:
		if x.DataDirectory != nil || x.IndexDirectory != nil || x.TableSpace != "" {
			return denied
		}
	case *ast.SubPartitionDefinitionOptions:
		if x.DataDirectory != nil || x.IndexDirectory != nil || x.TableSpace != "" {
			return denied
		}
	case *ast.PartitionEngine:
		if !localEngine(x.Name) {
			return denied
		}
	}
	return nil
}
