package main

import (
	"context"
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

type sessionConnector struct{ driver.Connector }

func (c sessionConnector) Connect(ctx context.Context) (driver.Conn, error) {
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
