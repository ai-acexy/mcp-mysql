package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

func TestProfileCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		pool := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(ctx context.Context) error {
			n := calls.Add(1)
			time.Sleep(time.Millisecond)
			if n == 1 {
				return errors.New("sensitive details")
			}
			return nil
		}})}
		defer pool.Close()
		rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"dev": {}}}, dbs: map[string]*profilePool{"dev": pool}, revision: 1}
		var group sync.WaitGroup
		for range 20 {
			group.Go(func() {
				info := rt.list(t.Context()).Profiles[0]
				if info.Available || info.Reason == "" || strings.Contains(info.Reason, "sensitive") {
					t.Error("wrong cached failure")
				}
			})
		}
		group.Wait()
		advance(29 * time.Second)
		if rt.list(t.Context()).Profiles[0].Available || calls.Load() != 1 {
			t.Fatal("expected one shared ping")
		}
		advance(time.Second)
		if !rt.list(t.Context()).Profiles[0].Available || calls.Load() != 2 {
			t.Fatal("expired status not refreshed")
		}
		if !rt.list(t.Context()).Profiles[0].Available || calls.Load() != 2 {
			t.Fatal("success not cached")
		}
	})
}

func TestCancelledProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		pool := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(ctx context.Context) error {
			if calls.Add(1) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}})}
		defer pool.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var group sync.WaitGroup
		group.Go(func() { pool.probe(ctx, false) })
		synctest.Wait()
		group.Go(func() {
			if pool.probe(t.Context(), false) != "" {
				t.Error("cancelled probe poisoned cache")
			}
		})
		synctest.Wait()
		cancel()
		group.Wait()
		if calls.Load() != 2 {
			t.Fatal("expected retry by live waiter")
		}
	})
}

func TestIdlePingUpdatesCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &idleTestConnector{}
		pool := &profilePool{}
		pool.DB = sql.OpenDB(keepAliveConnector{Connector: c, health: &pool.health})
		defer pool.Close()
		if pool.probe(t.Context(), false) != "" {
			t.Fatal("initial ping")
		}
		advance(31 * time.Second)
		s := c.sessions[0]
		if pool.probe(t.Context(), false) != "" || s.pings.Load() != 2 {
			t.Fatal("keepalive success not reused")
		}
		s.stall.Store(true)
		advance(33 * time.Second)
		if !strings.Contains(pool.probe(t.Context(), false), "deadline") || len(c.sessions) != 1 {
			t.Fatal("keepalive failure not reused")
		}
	})
}
