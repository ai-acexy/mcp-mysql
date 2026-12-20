package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToolAdmission(t *testing.T) {
	for _, size := range []int{1, 8 << 20} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			handle := limitToolCalls(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			})
			req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "sql_execute", Arguments: make([]byte, size)}}
			for range min(maxSQLCalls, maxArgumentBytes/size) {
				go handle(ctx, "tools/call", req)
			}
			synctest.Wait()
			once, stop := context.WithCancel(t.Context())
			stop()
			res, err := handle(once, "tools/call", req)
			if err != nil || res.(*mcp.CallToolResult).StructuredContent != serverBusy {
				t.Fatal("excess call admitted", err)
			}
			cancel()
			synctest.Wait()
			if _, err := handle(once, "tools/call", req); !errors.Is(err, context.Canceled) {
				t.Fatal("capacity not released")
			}
		})
	}
}

func TestPoolWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := &profilePool{DB: sql.OpenDB(sessionConnector{Connector: &idleTestConnector{}})}
		defer pool.Close()
		pool.SetMaxOpenConns(1)
		held := borrow(t, pool.DB)
		defer held.Close()
		active, expire := context.WithCancel(t.Context())
		defer expire()
		target := queryTarget{pool: pool, active: active}
		timed, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		if _, err := target.borrow(timed); err != poolBusy {
			t.Fatal("busy pool", err)
		}
		done := make(chan error, 1)
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _, err := target.borrow(ctx); done <- err }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) && toolDiagnostic(err).Code != "CANCELLED" {
			t.Fatal("request cancellation did not interrupt pool wait", err)
		}
		go func() { _, err := target.borrow(t.Context()); done <- err }()
		synctest.Wait()
		if pool.Stats().WaitCount != 3 {
			t.Fatal("request did not reach the connection pool")
		}
		expire()
		if err := <-done; err != configurationChanged {
			t.Fatal("reload must interrupt pool wait", err)
		}
		if err := held.PingContext(t.Context()); err != nil {
			t.Fatal("reload interrupted borrowed connection", err)
		}
	})
}

type reloadSession struct {
	countingSession
	expire context.CancelFunc
}

func (s *reloadSession) QueryContext(ctx context.Context, sql string, values []driver.NamedValue) (driver.Rows, error) {
	if len(s.calls) == 0 {
		s.expire()
	}
	return s.countingSession.QueryContext(ctx, sql, values)
}

func TestReloadDuringSessionInit(t *testing.T) {
	active, expire := context.WithCancel(t.Context())
	defer expire()
	s := &reloadSession{expire: expire}
	pool := &profilePool{}
	pool.DB = sql.OpenDB(sessionConnector{Connector: countingConnector{session: s}})
	defer pool.Close()
	g := queryTarget{pool: pool, active: active}
	p := config.Profile{Policy: config.Policy{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true}}, QueryTimeout: time.Second, MaxOpen: 1, MaxRows: 1, MaxBytes: 256}
	_, err := g.runQuery(t.Context(), p, executeInput{SQL: "SELECT 1"})
	if err != configurationChanged || len(s.calls) != 1 || pool.Stats().InUse != 0 {
		t.Fatal("stale query sent or capacity leaked", err, s.calls)
	}
}
