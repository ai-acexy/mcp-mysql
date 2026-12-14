package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"net"
	"sync"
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

type keepAliveConnector struct {
	driver.Connector
	health *poolHealth
}

func (c keepAliveConnector) Connect(ctx context.Context) (driver.Conn, error) {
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
	return &keepAliveConn{mysqlSession: session, health: c.health, wire: wire}, nil
}

type keepAliveConn struct {
	mysqlSession
	health      *poolHealth
	mu          sync.Mutex
	idle        *time.Timer
	wire        *wireHandle
	pinging     chan struct{}
	cancel      context.CancelFunc
	closed      bool
	mode        string
	initialized bool
}

// database/sql 在归还物理连接时调用 IsValid，借出前调用 ResetSession。
// 直接探测这条连接，避免从池中借到其他连接或刷新池的空闲回收时间。
func (c *keepAliveConn) IsValid() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !c.mysqlSession.IsValid() {
		return false
	}
	c.stopLocked()
	var timer *time.Timer
	timer = time.AfterFunc(30*time.Second, func() {
		c.mu.Lock()
		if c.idle != timer {
			c.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c.pinging = make(chan struct{})
		c.cancel = cancel
		c.mu.Unlock()
		start := c.health.version()
		err := c.mysqlSession.Ping(ctx)
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		close(c.pinging)
		c.pinging = nil
		c.cancel = nil
		c.health.idleResult(start, err)
		if err != nil {
			c.closeLocked()
			return
		}
		if c.idle == timer {
			timer.Reset(30 * time.Second)
		}
	})
	c.idle = timer
	return true
}

func (c *keepAliveConn) stopLocked() {
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
}

// 借出时仅等待正在执行的 Ping；请求取消会主动打断底层连接。
func (c *keepAliveConn) stopPing(ctx context.Context) {
	c.mu.Lock()
	c.stopLocked()
	done, cancel := c.pinging, c.cancel
	c.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
		cancel()
		c.wire.abort()
		<-done
	}
}
func (c *keepAliveConn) ResetSession(ctx context.Context) error {
	c.stopPing(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || ctx.Err() != nil {
		return driver.ErrBadConn
	}
	return c.mysqlSession.ResetSession(ctx)
}
func (c *keepAliveConn) Close() error {
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
	}
	c.mu.Unlock()
	c.stopPing(context.Background())
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

func (c *keepAliveConn) closeLocked() error {
	c.stopLocked()
	if c.closed {
		return nil
	}
	c.closed = true
	// 驱动关闭会发送 COM_QUIT，防止对端停止读取导致旧池一直无法释放。
	if c.wire != nil && c.wire.conn != nil {
		timer := time.AfterFunc(3*time.Second, c.wire.abort)
		defer timer.Stop()
	}
	return c.mysqlSession.Close()
}
