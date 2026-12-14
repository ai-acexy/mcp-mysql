package main

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

// 状态跟随物理连接池，替换同名连接时不继承旧结果。
type profilePool struct {
	*sql.DB
	health poolHealth
	users  sync.WaitGroup
}

type poolHealth struct {
	mu         sync.Mutex
	expires    time.Time
	failure    *diagnostic
	probing    chan struct{}
	generation uint64
}

func pingReason(err error) *diagnostic {
	if err == nil {
		return nil
	}
	return databaseError("ping", err)
}

func (h *poolHealth) invalidate() {
	h.mu.Lock()
	h.generation++
	h.expires = time.Time{}
	h.mu.Unlock()
}

var healthChanged = problem("POOL", "HEALTH_CHANGED", "Health changed during the probe.", "Check status again.")
var poolBusy = problem("POOL", "POOL_BUSY", "All connections are in use. Health is unknown.", "Check again later.")

func (p *profilePool) busy() bool {
	st := p.Stats()
	return st.MaxOpenConnections > 0 && st.InUse >= st.MaxOpenConnections
}

func (h *poolHealth) record(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.generation++
	h.failure = pingReason(err)
	h.expires = time.Now().Add(30 * time.Second)
}

// 后完成的旧探测不得覆盖更新的业务执行结果。
func (h *poolHealth) version() uint64 { h.mu.Lock(); defer h.mu.Unlock(); return h.generation }
func (h *poolHealth) idleResult(start uint64, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if start != h.generation {
		return
	}
	h.generation++
	if err != nil {
		h.expires = time.Time{}
		return
	}
	h.failure = nil
	h.expires = time.Now().Add(30 * time.Second)
}

// 不持锁执行 Ping，避免与空闲保活、连接借出互相等待。
// 等待者可独立取消。发起者取消时，不将取消结果缓存为连接故障。
func (p *profilePool) probe(ctx context.Context, force bool) *diagnostic {
	h := &p.health
	for {
		h.mu.Lock()
		if !force && time.Now().Before(h.expires) {
			reason := h.failure
			h.mu.Unlock()
			return reason
		}
		if pending := h.probing; pending != nil {
			h.mu.Unlock()
			select {
			case <-ctx.Done():
				return pingReason(ctx.Err())
			case <-pending:
				continue
			}
		}
		if p.busy() {
			h.mu.Unlock()
			return poolBusy
		}
		start := h.generation
		h.probing = make(chan struct{})
		h.mu.Unlock()
		err := p.PingContext(ctx)
		busy := err != nil && ctx.Err() != nil && p.busy()
		result := pingReason(err)
		h.mu.Lock()
		if start != h.generation {
			if time.Now().Before(h.expires) {
				result = h.failure
			} else {
				result = healthChanged
			}
		} else if start == h.generation && !busy && (ctx.Err() == nil || context.Cause(ctx) == errProbeTimeout) {
			h.failure = result
			h.expires = time.Now().Add(30 * time.Second)
			h.generation++
		}
		close(h.probing)
		h.probing = nil
		h.mu.Unlock()
		if busy {
			return poolBusy
		}
		return result
	}
}
