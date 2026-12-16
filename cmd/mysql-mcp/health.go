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
	health poolHealth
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
		} else if !busy && (ctx.Err() == nil || context.Cause(ctx) == errProbeTimeout) {
			h.failure = result
			h.expires = time.Now().Add(healthTTL)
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
