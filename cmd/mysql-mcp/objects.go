package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/go-sql-driver/mysql"
)

// 仅在物理连接第一次执行 SQL 时检查。工具禁止 USE、SET 以及修改会话的语句。
func sessionMode(ctx context.Context, conn *sql.Conn, database string) (string, error) {
	var mode string
	var initialized bool
	err := conn.Raw(func(c any) error {
		session := c.(*keepAliveConn)
		mode, initialized = session.mode, session.initialized
		return nil
	})
	if err != nil || initialized {
		return mode, err
	}
	var name, charset, connectionCharset, version string
	var auto bool
	const inspect = "SELECT @@SESSION.sql_mode,DATABASE(),@@character_set_client,@@character_set_connection,VERSION(),@@SESSION.autocommit"
	err = conn.QueryRowContext(ctx, inspect).Scan(&mode, &name, &charset, &connectionCharset, &version, &auto)
	if err != nil {
		return "", databaseError("initialize session", err)
	}
	if err = sessionError(name == database, charset, connectionCharset, version); err != nil {
		return "", err
	}
	if !auto {
		if _, err = conn.ExecContext(ctx, "SET SESSION autocommit=1"); err != nil {
			return "", databaseError("enable autocommit", err)
		}
	}
	err = conn.Raw(func(c any) error {
		session := c.(*keepAliveConn)
		session.mode, session.initialized = mode, true
		return nil
	})
	return mode, err
}

func discard(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

func mutate(ctx context.Context, conn *sql.Conn, statement string, values []any) ([]byte, error) {
	r, err := conn.ExecContext(ctx, statement, values...)
	if err != nil {
		var server *mysql.MySQLError
		if !errors.As(err, &server) {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			d := databaseError("write", err)
			d.OutcomeUnknown = true
			d.Hint = "Verify the write outcome. Never retry automatically. " + d.Hint
			return nil, d
		}
		return nil, databaseError("write", err)
	}
	rows, err := r.RowsAffected()
	if err != nil {
		d := problem("SQL", "OUTCOME_UNKNOWN", "Cannot determine affected rows.", "Verify the result. Never retry automatically.")
		d.OutcomeUnknown = true
		return nil, d
	}
	id, _ := r.LastInsertId()
	out := map[string]string{"affectedRows": fmt.Sprint(rows)}
	if id != 0 {
		out["lastInsertId"] = fmt.Sprint(id)
	}
	return json.Marshal(out)
}
