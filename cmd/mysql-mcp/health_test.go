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
		rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"dev": {}}}, pools: map[string]*profilePool{"dev": pool}, revision: 1}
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
		group.Go(func() { pool.probe(ctx, false, nil) })
		synctest.Wait()
		group.Go(func() {
			if pool.probe(t.Context(), false, nil) != nil {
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

func TestModeFailureAndConcurrentExecution(t *testing.T) {
	p := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(context.Context) error { return nil }})}
	defer p.Close()
	failure := databaseError("check table name mode", errors.New("unavailable"))
	got := p.probe(t.Context(), true, func() *diagnostic {
		p.health.update(true)
		return failure
	})
	if got != failure || p.probe(t.Context(), false, nil) != nil {
		t.Fatal("mode failure must be reported without overwriting newer SQL health")
	}
}

func TestFailedPingCannotSkipModeCheck(t *testing.T) {
	p := &profilePool{}
	p.DB = sql.OpenDB(probeDriver{ping: func(context.Context) error {
		p.health.update(true)
		return errors.New("ping failed")
	}})
	defer p.Close()
	got := p.probe(t.Context(), true, func() *diagnostic {
		t.Fatal("mode check ran after ping failure")
		return nil
	})
	if got == nil || p.probe(t.Context(), false, nil) != nil {
		t.Fatal("concurrent success cannot verify a pending mode check")
	}
}

func TestBusyPoolAndRecovery(t *testing.T) {
	pool := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(context.Context) error { return nil }})}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	c := borrow(t, pool.DB)
	if pool.probe(t.Context(), false, nil) != poolBusy {
		t.Fatal("busy not identified")
	}
	c.Close()
	if pool.probe(t.Context(), false, nil) != nil {
		t.Fatal("busy cached as failure")
	}
	pool.health.update(false)
	if pool.probe(t.Context(), false, nil) != nil {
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
		rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"dev": {ConnectTimeout: 8 * time.Second}}}, pools: map[string]*profilePool{"dev": pool}}
		rt.probeProfiles(t.Context(), true)
		rt.probeProfiles(t.Context(), true)
		if len(budgets) != 2 || budgets[0] != 5*time.Second || budgets[1] != 3*time.Second {
			t.Fatal(budgets)
		}
	})
}

func TestProbeDeadlines(t *testing.T) {
	for _, tc := range []struct {
		force  bool
		budget time.Duration
	}{{false, 3 * time.Second}, {true, 5 * time.Second}} {
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			slow := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(ctx context.Context) error {
				if calls.Add(1) == 1 {
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			}})}
			defer slow.Close()
			fast := &profilePool{DB: sql.OpenDB(probeDriver{ping: func(context.Context) error { return nil }})}
			defer fast.Close()
			rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"fast": {}, "slow": {ConnectTimeout: time.Minute}}}, pools: map[string]*profilePool{"fast": fast, "slow": slow}}
			if tc.force {
				slow.health.update(true)
			}
			start := time.Now()
			result, _ := rt.probeProfiles(t.Context(), tc.force)
			got := result.Profiles
			if time.Since(start) != tc.budget || !got[0].Available || got[1].Status != "unknown" || got[1].Failure != probePending {
				t.Fatal("probe budget not enforced", got)
			}
			if !rt.list(t.Context()).Profiles[1].Available || calls.Load() != 2 {
				t.Fatal("probe timeout cached as failure")
			}
		})
	}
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
	go func() { done <- p.probe(t.Context(), false, nil) }()
	<-started
	p.health.update(true)
	close(release)
	if d := <-done; d != nil || p.probe(t.Context(), false, nil) != nil {
		t.Fatal("old failure replaced success", d)
	}
	p.health.update(false)
	c := borrow(t, p.DB)
	defer c.Close()
	rt := databaseRuntime{spec: config.Config{Profiles: map[string]config.Profile{"dev": {}}}, pools: map[string]*profilePool{"dev": p}}
	info := rt.list(t.Context()).Profiles[0]
	if info.Status != "unknown" || info.Available || info.Failure != poolBusy {
		t.Fatalf("pool busy: %+v", info)
	}
}
