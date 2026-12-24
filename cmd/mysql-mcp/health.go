package main

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

const healthTTL = 30 * time.Second

// Health belongs to the pool. A replacement with the same alias starts with no cached status.
type profilePool struct {
	*sql.DB
	connector sessionConnector
	health    poolHealth
}

type poolHealth struct {
	mu         sync.Mutex
	expires    time.Time
	failure    *diagnostic
	probing    chan struct{}
	generation uint64
}

// 定向重连只读取其他连接的缓存，不能为刷新列表额外访问它们。
func (h *poolHealth) cached() (bool, *diagnostic) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return time.Now().Before(h.expires), h.failure
}

func pingReason(err error) *diagnostic {
	if err == nil {
		return nil
	}
	return databaseError("ping", err)
}

var healthChanged = problem("POOL", "HEALTH_CHANGED", "Health changed during the probe.", "Check status again.")
var poolBusy = problem("POOL", "POOL_BUSY", "All connections are in use. Health is unknown.", "Check again later.")

func (p *profilePool) busy() bool {
	st := p.Stats()
	return st.MaxOpenConnections > 0 && st.InUse >= st.MaxOpenConnections
}

// Only SQL calls advance the generation so a late ping cannot overwrite a newer result.
func (h *poolHealth) update(connected bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.generation++
	h.expires = time.Time{}
	h.failure = nil
	if connected {
		h.expires = time.Now().Add(healthTTL)
	}
}

// Waiters cancel independently. Never cache the initiating caller's cancellation as a connection failure.
func (p *profilePool) probe(ctx context.Context, force bool, afterPing func() *diagnostic) *diagnostic {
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
		result := pingReason(err)
		busy := err != nil && ctx.Err() != nil && p.busy()
		// 候选配置的额外检查与 Ping 共用一次缓存提交，避免短暂写入错误的成功状态。
		if result == nil && afterPing != nil {
			result = afterPing()
		}
		h.mu.Lock()
		if start == h.generation {
			if force && context.Cause(ctx) == errListTimeout {
				// 重载复用旧池时，过期前的成功缓存不能掩盖本轮探测超时。
				h.expires = time.Time{}
				h.failure = nil
			} else if !busy && (ctx.Err() == nil || context.Cause(ctx) == errProbeTimeout) {
				h.failure = result
				h.expires = time.Now().Add(healthTTL)
			}
		} else if afterPing == nil || result == nil {
			// 新 SQL 结果优先于旧 Ping，但不能代替未完成或失败的模式检查。
			result = healthChanged
			if time.Now().Before(h.expires) {
				result = h.failure
			}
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
