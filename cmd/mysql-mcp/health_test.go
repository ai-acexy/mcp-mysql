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
				if info.Available || info.Failure == nil || strings.Contains(info.Failure.Error(), "sensitive") {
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
			if pool.probe(t.Context(), false) != nil {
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
		if pool.probe(t.Context(), false) != nil {
			t.Fatal("initial ping")
		}
		advance(31 * time.Second)
		s := c.sessions[0]
		if pool.probe(t.Context(), false) != nil || s.pings.Load() != 2 {
			t.Fatal("keepalive success not reused")
		}
		s.stall.Store(true)
		advance(33 * time.Second)
		if pool.probe(t.Context(), false) != nil || len(c.sessions) != 2 {
			t.Fatal("failed idle connection did not trigger a fresh probe")
		}
	})
}

func TestBusyPoolAndRecovery(t *testing.T) {
	pool := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(context.Context) error { return nil }})}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	c := borrow(t, pool.DB)
	if pool.probe(t.Context(), false) != poolBusy {
		t.Fatal("busy not identified")
	}
	c.Close()
	if pool.probe(t.Context(), false) != nil {
		t.Fatal("busy cached as failure")
	}
	pool.health.invalidate()
	if pool.probe(t.Context(), false) != nil {
		t.Fatal("recovery failed")
	}
}

func TestColdAndIdleProbeTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var budgets []time.Duration
		pool := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(ctx context.Context) error {
			d, _ := ctx.Deadline()
			budgets = append(budgets, time.Until(d))
			return nil
		}})}
		defer pool.Close()
		rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"dev": {ConnectTimeout: 8 * time.Second}}}, dbs: map[string]*profilePool{"dev": pool}}
		rt.list(t.Context())
		rt.probeProfiles(t.Context(), true)
		if len(budgets) != 2 || budgets[0] != 8*time.Second || budgets[1] != 3*time.Second {
			t.Fatal(budgets)
		}
	})
}

func TestStaleProbeAndBusyStatus(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	p := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(context.Context) error {
		close(started)
		<-release
		return errors.New("obsolete")
	}})}
	defer p.Close()
	p.SetMaxOpenConns(1)
	done := make(chan *diagnostic, 1)
	go func() { done <- p.probe(t.Context(), false) }()
	<-started
	p.health.record(nil)
	close(release)
	if d := <-done; d != nil || p.probe(t.Context(), false) != nil {
		t.Fatal("old failure replaced success", d)
	}
	stamp := p.health.version()
	p.health.invalidate()
	p.health.idleResult(stamp, nil)
	c := borrow(t, p.DB)
	defer c.Close()
	rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"dev": {}}}, dbs: map[string]*profilePool{"dev": p}}
	info := rt.list(t.Context()).Profiles[0]
	if info.Status != "unknown" || info.Available || info.Failure != poolBusy {
		t.Fatalf("pool busy: %+v", info)
	}
}
