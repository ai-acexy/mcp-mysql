package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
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
	stall         atomic.Bool
}

func (s *idleTestSession) IsValid() bool                      { return s.closed.Load() == 0 }
func (s *idleTestSession) ResetSession(context.Context) error { return nil }
func (s *idleTestSession) Close() error                       { s.closed.Add(1); return nil }
func (s *idleTestSession) Ping(ctx context.Context) error {
	s.pings.Add(1)
	if s.stall.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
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

func TestKeepAliveIdleSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &idleTestConnector{}
		db := sql.OpenDB(keepAliveConnector{Connector: connector, health: &poolHealth{}})
		defer db.Close()
		db.SetConnMaxIdleTime(2 * time.Minute)
		advance(time.Minute)
		if len(connector.sessions) != 0 {
			t.Fatal("keepalive opened a connection")
		}
		a, b := borrow(t, db), borrow(t, db)
		first, second := connector.sessions[0], connector.sessions[1]
		a.Close()
		advance(29 * time.Second)
		if first.pings.Load() != 0 {
			t.Fatal("early ping")
		}
		advance(time.Second)
		if first.pings.Load() != 1 || second.pings.Load() != 0 {
			t.Fatal("expected only the idle connection to be pinged")
		}
		b.Close()
		advance(30 * time.Second)
		if first.pings.Load() != 2 || second.pings.Load() != 1 {
			t.Fatal("expected independent idle pings")
		}
		held := borrow(t, db)
		advance(31 * time.Second)
		if second.pings.Load() != 1 || first.pings.Load() != 3 {
			t.Fatal("pinged checked-out connection")
		}
		held.Close()
		advance(29 * time.Second)
		if second.pings.Load() != 1 {
			t.Fatal("checkout failed to restart idle clock")
		}
		advance(2 * time.Second)
		if first.closed.Load() != 1 || second.pings.Load() != 2 {
			t.Fatal("pool idle expiry or resumed ping failed")
		}
		db.Close()
		advance(time.Minute)
		if second.closed.Load() != 1 || second.pings.Load() != 2 {
			t.Fatal("ping after pool shutdown")
		}
	})
}

func TestKeepAliveTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &idleTestConnector{}
		db := sql.OpenDB(keepAliveConnector{Connector: connector, health: &poolHealth{}})
		defer db.Close()
		c := borrow(t, db)
		first := connector.sessions[0]
		first.stall.Store(true)
		c.Close()
		advance(34 * time.Second)
		if first.closed.Load() != 1 || first.pings.Load() != 1 || len(connector.sessions) != 1 {
			t.Fatal("failed ping must close without reconnecting")
		}
		next := borrow(t, db)
		defer next.Close()
		if len(connector.sessions) != 2 || first.closed.Load() != 1 {
			t.Fatal("pool reused failed session or closed it twice")
		}
	})
}

func TestCancelDuringIdlePing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &idleTestConnector{}
		db := sql.OpenDB(keepAliveConnector{Connector: c, health: &poolHealth{}})
		defer db.Close()
		db.SetMaxOpenConns(1)
		conn := borrow(t, db)
		c.sessions[0].stall.Store(true)
		conn.Close()
		advance(30 * time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		if next, err := db.Conn(ctx); err == nil {
			next.Close()
			t.Fatal("borrowed aborted session")
		}
		if time.Since(start) > 100*time.Millisecond || c.sessions[0].closed.Load() != 1 {
			t.Fatal("checkout waited for background timeout")
		}
	})
}
