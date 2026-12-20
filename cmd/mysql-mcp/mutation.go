package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/go-sql-driver/mysql"
)

func executeMutation(ctx context.Context, conn *sql.Conn, statement string, values []any) (string, error) {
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
			return "", d
		}
		d.OutcomeUnknown = true
		d.Hint = "Changes may have been applied in part or in full. Verify before retrying. Never retry automatically. " + d.Hint
		return "", d
	}
	rows, err := r.RowsAffected()
	if err != nil {
		d := problem("SQL", "OUTCOME_UNKNOWN", "Cannot determine affected rows.", "Verify the result. Never retry automatically.")
		d.OutcomeUnknown = true
		return "", d
	}
	out := struct {
		AffectedRows string `json:"affectedRows"`
		LastInsertID string `json:"lastInsertId,omitempty"`
	}{AffectedRows: strconv.FormatInt(rows, 10)}
	if id, err := r.LastInsertId(); err == nil && id != 0 {
		// MySQL 的插入 ID 是无符号数，驱动的 int64 转换保留了原始位。
		out.LastInsertID = strconv.FormatUint(uint64(id), 10)
	}
	data, err := json.Marshal(out)
	return string(data), err
}
