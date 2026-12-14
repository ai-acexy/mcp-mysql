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

func TestIdleSessionLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := &idleTestConnector{}
		db := sql.OpenDB(sessionConnector{connector})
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
