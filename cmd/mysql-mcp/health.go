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
}

type poolHealth struct {
	mu      sync.Mutex
	expires time.Time
	reason  string
	probing chan struct{}
}

func pingReason(err error) string {
	if err == nil {
		return ""
	}
	return databaseError("ping", err).Error()
}

func (h *poolHealth) record(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reason = pingReason(err)
	h.expires = time.Now().Add(30 * time.Second)
}

// 不持锁执行 Ping，避免与空闲保活、连接借出互相等待。
// 等待者可独立取消。发起者取消时，不将取消结果缓存为连接故障。
func (p *profilePool) probe(ctx context.Context, force bool) string {
	h := &p.health
	for {
		h.mu.Lock()
		if !force && time.Now().Before(h.expires) {
			reason := h.reason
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
		h.probing = make(chan struct{})
		h.mu.Unlock()
		err := p.PingContext(ctx)
		if ctx.Err() == nil || context.Cause(ctx) == errProbeTimeout {
			h.record(err)
		}
		h.mu.Lock()
		close(h.probing)
		h.probing = nil
		h.mu.Unlock()
		return pingReason(err)
	}
}
