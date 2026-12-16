package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/go-sql-driver/mysql"
)

// Check each physical connection once. Tools reject USE, SET and other session changes.
func sessionMode(ctx context.Context, conn *sql.Conn, database string) (string, error) {
	var mode string
	var initialized bool
	err := conn.Raw(func(c any) error {
		session := c.(*sessionConn)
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
		session := c.(*sessionConn)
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
		if !errors.As(err, &server) && ctx.Err() != nil {
			err = ctx.Err()
		}
		d := databaseError("write", err)
		// Syntax and authorization failures precede writes. Other errors may follow a partial write.
		switch d.MySQLCode {
		case 1064, 1142, 1143:
			return nil, d
		}
		d.OutcomeUnknown = true
		d.Hint = "Changes may have been applied in part or in full. Verify before retrying. Never retry automatically. " + d.Hint
		return nil, d
	}
	rows, err := r.RowsAffected()
	if err != nil {
		d := problem("SQL", "OUTCOME_UNKNOWN", "Cannot determine affected rows.", "Verify the result. Never retry automatically.")
		d.OutcomeUnknown = true
		return nil, d
	}
	out := map[string]string{"affectedRows": fmt.Sprint(rows)}
	if id, err := r.LastInsertId(); err == nil && id != 0 {
		// Recover the original unsigned bits from the driver's signed conversion of the MySQL OK packet.
		out["lastInsertId"] = strconv.FormatUint(uint64(id), 10)
	}
	return json.Marshal(out)
}
