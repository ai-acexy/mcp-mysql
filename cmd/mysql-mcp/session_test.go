package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-sql-driver/mysql"
)

type idleTestConnector struct {
	driver.Connector
	sessions []*idleTestSession
}

func (c *idleTestConnector) Connect(context.Context) (driver.Conn, error) {
	s := &idleTestSession{}
	c.sessions = append(c.sessions, s)
	return s, nil
}

type idleTestSession struct {
	mysqlSession
	pings, closed atomic.Int32
}

func (s *idleTestSession) IsValid() bool                      { return s.closed.Load() == 0 }
func (s *idleTestSession) ResetSession(context.Context) error { return nil }
func (s *idleTestSession) Close() error                       { s.closed.Add(1); return nil }
func (s *idleTestSession) Ping(ctx context.Context) error {
	s.pings.Add(1)

	return nil
}

func borrow(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func advance(d time.Duration) { time.Sleep(d); synctest.Wait() }

type replacementConnector struct {
	driver.Connector
	attempts atomic.Int32
}

func (c *replacementConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if c.attempts.Add(1) == 2 {
		return c.Connector.Connect(ctx)
	}
	return &idleTestSession{}, nil
}

func TestBackgroundHandshakeTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 模拟隧道已建立但 MySQL 迟迟不发握手包，不依赖通道读写期限。
		client, peer := net.Pipe()
		defer peer.Close()
		cfg := mysql.NewConfig()
		cfg.Timeout = time.Second
		cfg.Logger = &mysql.NopLogger{}
		cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return client, nil }
		connector, err := mysql.NewConnector(cfg)
		if err != nil {
			t.Fatal(err)
		}
		c := &replacementConnector{Connector: connector}
		db := sql.OpenDB(sessionConnector{Connector: c, connectTimeout: cfg.Timeout})
		defer db.Close()
		db.SetMaxOpenConns(1)
		held := borrow(t, db)
		wait, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			conn, err := db.Conn(wait)
			if conn != nil {
				conn.Close()
			}
			done <- err
		}()
		synctest.Wait()
		discard(held)
		synctest.Wait()
		if c.attempts.Load() != 2 {
			t.Fatal("expected background replacement")
		}
		advance(time.Second)
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) || wait.Err() != nil || db.Stats().OpenConnections != 0 {
				t.Fatal("handshake did not release pool capacity before caller timeout", err)
			}
		default:
			t.Fatal("background handshake outlived connect timeout")
		}
		next := borrow(t, db)
		advance(2 * time.Second)
		if err := next.PingContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		next.Close()
	})
}

func TestIdleSessionLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &idleTestConnector{}
		db := sql.OpenDB(sessionConnector{Connector: connector})
		defer db.Close()
		db.SetConnMaxIdleTime(2 * time.Minute)
		conn := borrow(t, db)
		s := connector.sessions[0]
		conn.Close()
		advance(90 * time.Second)
		if s.pings.Load() != 0 || s.closed.Load() != 0 {
			t.Fatal("idle connections should not generate traffic")
		}
		if err := db.PingContext(t.Context()); err != nil || s.pings.Load() != 1 {
			t.Fatal("on-demand ping did not reuse the connection", err)
		}
		advance(121 * time.Second)
		if s.closed.Load() != 1 || s.pings.Load() != 1 || len(connector.sessions) != 1 {
			t.Fatal("pool did not retire idle connection quietly")
		}
	})
}
