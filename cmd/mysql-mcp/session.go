package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"net"
	"time"
)

// 保留 MySQL 驱动的上下文和参数绑定能力。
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

// 将拨号得到的传输绑定到本次新建的物理连接，供取消和提前截断使用。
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
}

// 连接由 database/sql 独占借出，空闲回收和再次借出均交给标准库与原驱动。
func (c *sessionConn) Close() error {
	// 驱动关闭会发送 COM_QUIT，防止对端停止读取导致旧池一直无法释放。
	if c.wire != nil && c.wire.conn != nil {
		timer := time.AfterFunc(3*time.Second, c.wire.abort)
		defer timer.Stop()
	}
	return c.mysqlSession.Close()
}
