package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ai-acexy/mcp-mysql/internal/query"
)

type executor interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

const objectSQL = `SELECT COUNT(*) FROM information_schema.TABLES
 WHERE BINARY TABLE_SCHEMA=BINARY ? AND BINARY TABLE_NAME=BINARY ?
 AND TABLE_TYPE='BASE TABLE' AND ENGINE='InnoDB'`

// 触发器元数据可能对普通账号不可见，只接受可证明可见性的直接授权。
const writeSQL = `SELECT
 EXISTS(SELECT 1 FROM (
 SELECT GRANTEE FROM information_schema.USER_PRIVILEGES WHERE PRIVILEGE_TYPE='TRIGGER'
 UNION ALL SELECT GRANTEE FROM information_schema.SCHEMA_PRIVILEGES WHERE PRIVILEGE_TYPE='TRIGGER' AND TABLE_SCHEMA=?
 UNION ALL SELECT GRANTEE FROM information_schema.TABLE_PRIVILEGES WHERE PRIVILEGE_TYPE='TRIGGER' AND TABLE_SCHEMA=? AND TABLE_NAME=?
 ) grants_for_table WHERE GRANTEE=CONCAT(QUOTE(SUBSTRING_INDEX(CURRENT_USER(),'@',1)), '@', QUOTE(SUBSTRING_INDEX(CURRENT_USER(),'@',-1))))
 AND NOT EXISTS(SELECT 1 FROM information_schema.TRIGGERS WHERE EVENT_OBJECT_SCHEMA=? AND EVENT_OBJECT_TABLE=?)
 AND NOT EXISTS(SELECT 1 FROM information_schema.REFERENTIAL_CONSTRAINTS
 WHERE (CONSTRAINT_SCHEMA=? AND TABLE_NAME=?) OR (UNIQUE_CONSTRAINT_SCHEMA=? AND REFERENCED_TABLE_NAME=?))`

func verifyObjects(ctx context.Context, x executor, plan query.Plan) error {
	denied := errors.New("PERMISSION_DENIED: cannot verify table access or side effects. Check metadata visibility, InnoDB and write restrictions.")
	for _, t := range plan.Tables {
		d, n := t.Database, t.Table
		check := func() bool {
			var count int
			return x.QueryRowContext(ctx, objectSQL, d, n).Scan(&count) == nil && count == 1
		}
		if !check() {
			return denied
		}
		if !plan.DDL {
			// 标识符不能用值占位符。仅使用已核验的对象名，按 MySQL 标识符规则转义。
			quote := func(v string) string { return "`" + strings.ReplaceAll(v, "`", "``") + "`" }
			var one int
			err := x.QueryRowContext(ctx, "SELECT 1 FROM "+quote(d)+"."+quote(n)+" LIMIT 0").Scan(&one)
			if !errors.Is(err, sql.ErrNoRows) || !check() {
				return denied
			}
		}
		if plan.Write {
			var safe bool
			if err := x.QueryRowContext(ctx, writeSQL, d, d, n, d, n, d, n, d, n).Scan(&safe); err != nil || !safe {
				return denied
			}
		}
	}
	return nil
}

func mutate(ctx context.Context, x executor, tx *sql.Tx, statement string, values []any) (any, error) {
	r, err := x.ExecContext(ctx, statement, values...)
	if err != nil {
		if tx == nil {
			return nil, databaseError("DDL failed or outcome unknown", err)
		}
		return nil, databaseError("write", err)
	}
	rows, err := r.RowsAffected()
	if err != nil {
		return nil, errors.New("cannot determine affected rows")
	}
	id, _ := r.LastInsertId()
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return nil, errors.New("commit outcome unknown; do not retry automatically")
		}
	}
	out := map[string]string{"affectedRows": fmt.Sprint(rows)}
	if id != 0 {
		out["lastInsertId"] = fmt.Sprint(id)
	}
	return out, nil
}
