package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

// Preserve the MySQL driver's context support and parameter binding.
type mysqlSession interface {
	driver.Conn
	driver.Pinger
	driver.Validator
	driver.SessionResetter
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.QueryerContext
	driver.ExecerContext
	driver.NamedValueChecker
}

// Associate the dialed transport with its physical connection for cancellation and early truncation.
type wireKey struct{}
type wireHandle struct{ conn net.Conn }

func (w *wireHandle) abort() {
	if w != nil && w.conn != nil {
		w.conn.SetDeadline(time.Now())
		w.conn.Close()
	}
}

type sessionConnector struct {
	driver.Connector
	connectTimeout time.Duration
}

func (c sessionConnector) Connect(ctx context.Context) (driver.Conn, error) {
	// database/sql 后台补建连接时没有请求期限，超时必须覆盖隧道后的握手和认证。
	if c.connectTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.connectTimeout)
		defer cancel()
	}
	wire := new(wireHandle)
	raw, err := c.Connector.Connect(context.WithValue(ctx, wireKey{}, wire))
	if err != nil {
		return nil, err
	}
	session, ok := raw.(mysqlSession)
	if !ok {
		raw.Close()
		return nil, errors.New("MySQL driver lacks required connection interfaces")
	}
	return &sessionConn{mysqlSession: session, wire: wire}, nil
}

type sessionConn struct {
	mysqlSession
	wire        *wireHandle
	mode        string
	initialized bool
	folded      config.TablePermissions
}

// The pool lends each connection exclusively and handles idle cleanup and reuse with the driver.
func (c *sessionConn) Close() error {
	// Bound the COM_QUIT write so a stalled peer cannot block retirement of the old pool.
	if c.wire != nil && c.wire.conn != nil {
		timer := time.AfterFunc(3*time.Second, c.wire.abort)
		defer timer.Stop()
	}
	return c.mysqlSession.Close()
}

// Check each physical connection once. Tools reject USE, SET and other session changes.
func sessionMode(ctx context.Context, conn *sql.Conn, p *config.Policy) (string, error) {
	var mode string
	var initialized bool
	err := conn.Raw(func(c any) error {
		session := c.(*sessionConn)
		mode, initialized = session.mode, session.initialized
		if session.folded != nil {
			p.TablePermissions = session.folded
			p.FoldTableNames = true
		}
		return nil
	})
	if err != nil || initialized {
		return mode, err
	}
	var name, charset, connectionCharset, version string
	var auto bool
	const inspect = "SELECT @@SESSION.sql_mode,DATABASE(),@@character_set_client,@@character_set_connection,VERSION(),@@SESSION.autocommit"
	query := inspect
	var lower int
	fields := []any{&mode, &name, &charset, &connectionCharset, &version, &auto}
	if len(p.TablePermissions) > 0 {
		query += ",@@lower_case_table_names"
		fields = append(fields, &lower)
	}
	err = conn.QueryRowContext(ctx, query).Scan(fields...)
	if err != nil {
		return "", databaseError("initialize session", err)
	}
	if err = sessionError(name == p.Database, charset, connectionCharset, version); err != nil {
		return "", err
	}
	if lower != 0 {
		if lower < 1 || lower > 2 || !p.FoldTables() {
			return "", problem("CONFIG", "TABLE_NAME_CONFLICT", "Cannot match table rules under server case folding.", "Use distinct ASCII database and table names on a case-insensitive server.")
		}
	}
	if !auto {
		if _, err = conn.ExecContext(ctx, "SET SESSION autocommit=1"); err != nil {
			return "", databaseError("enable autocommit", err)
		}
	}
	err = conn.Raw(func(c any) error {
		session := c.(*sessionConn)
		session.mode, session.initialized = mode, true
		if p.FoldTableNames {
			session.folded = p.TablePermissions
		}
		return nil
	})
	return mode, err
}

func discard(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
