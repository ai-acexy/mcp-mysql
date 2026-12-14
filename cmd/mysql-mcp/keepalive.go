package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"sync"
	"time"
)

// 保留 MySQL 驱动的上下文、参数绑定和只读事务能力。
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

type keepAliveConnector struct {
	driver.Connector
	health *poolHealth
}

func (c keepAliveConnector) Connect(ctx context.Context) (driver.Conn, error) {
	raw, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	session, ok := raw.(mysqlSession)
	if !ok {
		raw.Close()
		return nil, errors.New("MySQL driver lacks required connection interfaces")
	}
	return &keepAliveConn{mysqlSession: session, health: c.health}, nil
}

type keepAliveConn struct {
	mysqlSession
	health *poolHealth
	mu     sync.Mutex
	idle   *time.Timer
	closed bool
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
		defer c.mu.Unlock()
		// Stop 可能遇到已触发但还在等锁的旧回调。
		if c.idle != timer {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := c.mysqlSession.Ping(ctx)
		c.health.record(err)
		if err != nil {
			c.closeLocked()
			return
		}
		timer.Reset(30 * time.Second)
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

func (c *keepAliveConn) ResetSession(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopLocked()
	if c.closed {
		return driver.ErrBadConn
	}
	return c.mysqlSession.ResetSession(ctx)
}

func (c *keepAliveConn) Close() error {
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
	return c.mysqlSession.Close()
}
