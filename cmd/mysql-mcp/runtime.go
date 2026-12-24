package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type databaseRuntime struct {
	mu           sync.RWMutex
	reloadMu     sync.Mutex
	retiring     atomic.Int32
	cleanup      sync.WaitGroup
	spec         config.Config
	descriptions []profileInfo
	pools        map[string]*profilePool
	poolErrors   map[string]*diagnostic
	revision     int
	active       context.Context
	expire       context.CancelFunc
}

func newRuntime(spec config.Config) *databaseRuntime {
	// Start with 52 random bits to leave room for increments within the JSON safe integer range.
	var seed [8]byte
	rand.Read(seed[:])
	initial := int(binary.BigEndian.Uint64(seed[:])>>12) + 1
	rt := &databaseRuntime{spec: spec, descriptions: describeProfiles(spec), pools: map[string]*profilePool{}, poolErrors: map[string]*diagnostic{}, revision: initial}
	rt.active, rt.expire = context.WithCancel(context.Background())
	for name, p := range spec.Profiles {
		rt.openPool(name, p)
	}
	return rt
}

// Keep a failed profile visible during startup and reload without using an old pool.
func (rt *databaseRuntime) openPool(name string, p config.Profile) *profilePool {
	db, err := newProfilePool(p)
	if err != nil {
		rt.poolErrors[name] = poolError(err)
		return nil
	}
	rt.pools[name] = db
	return db
}

func (rt *databaseRuntime) unavailable(name string) *diagnostic {
	if err := rt.poolErrors[name]; err != nil {
		return err
	}
	return problem("POOL", "PROFILE_UNAVAILABLE", "Connection pool unavailable.", "Check the profile configuration.")
}

func (rt *databaseRuntime) close() {
	rt.reloadMu.Lock()
	defer rt.reloadMu.Unlock()
	rt.mu.Lock()
	old := rt.pools
	rt.pools = nil
	if rt.expire != nil {
		rt.expire()
	}
	rt.mu.Unlock()
	defer rt.cleanup.Wait()
	for _, db := range old {
		db.Close()
	}
}

type reloadInput struct {
	Profile  *string `json:"profile,omitempty"`
	Revision *int    `json:"revision,omitempty"`
}

type reloadResult struct {
	profileList
	Reconnected        string   `json:"reconnected,omitempty"`
	Added              []string `json:"added"`
	Updated            []string `json:"updated"`
	Removed            []string `json:"removed"`
	Unchanged          []string `json:"unchanged"`
	ConnectionVerified bool     `json:"connectionVerified"`
	NextAction         string   `json:"nextAction"`
}

func (rt *databaseRuntime) reloadFailure(err error) *diagnostic {
	d := problem("CONFIG", "RELOAD_FAILED", "Previous configuration remains active.", "Report configuration issues and their locations. Correct the file before another user-requested reload.")
	var validation *config.ValidationError
	if errors.As(err, &validation) {
		d.Truncated = validation.Truncated
		for _, issue := range validation.Issues {
			// 仅信任已生效的可见范围，不从候选文件泄漏隐藏连接。
			if rt.spec.HTTP != nil {
				_, visible := rt.spec.Profiles[issue.Profile]
				if issue.Profile != "" && !visible || issue.Line == 0 {
					issue = config.Issue{Code: issue.Code, Path: "$", Message: "Configuration error outside the visible scope.", Hint: "Ask the operator to validate the file."}
				}
			}
			d.Issues = append(d.Issues, issue)
		}
	}
	return d
}

func (rt *databaseRuntime) reload(ctx context.Context, input reloadInput) (reloadResult, error) {
	if (input.Profile == nil) != (input.Revision == nil) {
		return reloadResult{}, problem("REQUEST", "INVALID_PARAMS", "Reconnect requires both profile and revision.", "Use the latest profile name and revision.")
	}
	if !rt.reloadMu.TryLock() {
		return reloadResult{}, problem("CONFIG", "RELOAD_BUSY", "Another reload is in progress.", "Report the busy state. Do not poll or retry automatically.")
	}
	defer rt.reloadMu.Unlock()
	if rt.retiring.Load() >= 2 {
		return reloadResult{}, problem("CONFIG", "RELOAD_BUSY", "Previous pools are still draining.", "Report the busy state. Do not poll or retry automatically.")
	}
	if err := ctx.Err(); err != nil {
		return reloadResult{}, err
	}
	// Only reload writes configuration. Prepare replacement pools while queries continue on the old configuration.
	if rt.pools == nil {
		return reloadResult{}, problem("CONFIG", "RELOAD_FAILED", "Server is stopping.", "Reconnect before continuing.")
	}
	if input.Profile != nil {
		return rt.reconnect(ctx, *input.Profile, *input.Revision)
	}
	spec, err := config.LoadYAML(rt.spec.YAMLPath)
	if err != nil {
		return reloadResult{}, rt.reloadFailure(err)
	}
	if !reflect.DeepEqual(spec.HTTP, rt.spec.HTTP) {
		return reloadResult{}, problem("CONFIG", "RESTART_REQUIRED", "Previous configuration remains active.", "Restart after transport or HTTP changes.")
	}
	out := reloadResult{Added: []string{}, Updated: []string{}, Removed: []string{}, Unchanged: []string{}, NextAction: "Use the returned profiles and revision directly for sql_execute. If the target is missing or unavailable, report it without switching profiles."}
	next := map[string]*profilePool{}
	candidate := databaseRuntime{spec: spec, descriptions: describeProfiles(spec), pools: next, poolErrors: map[string]*diagnostic{}, revision: rt.revision + 1}
	var created []*profilePool
	defer func() {
		for _, db := range created {
			db.Close()
		}
	}()
	for _, name := range slices.Sorted(maps.Keys(spec.Profiles)) {
		p := spec.Profiles[name]
		prev, ok := rt.spec.Profiles[name]
		same := ok && reflect.DeepEqual(p, prev)
		switch {
		case !ok:
			out.Added = append(out.Added, name)
		case !same:
			out.Updated = append(out.Updated, name)
		default:
			out.Unchanged = append(out.Unchanged, name)
		}
		// Reload certificates and keys even when their paths are unchanged because the files may have rotated.
		if same && rt.pools[name] != nil && p.CAFile == "" && p.SSH == nil {
			next[name] = rt.pools[name]
			continue
		}
		if db := candidate.openPool(name, p); db != nil {
			created = append(created, db)
		}
	}
	// Probe candidates outside the write lock. Never fall back to old permissions or credentials after failure.
	profiles, invalid := candidate.probeProfiles(ctx, true)
	if invalid != nil {
		return reloadResult{}, rt.reloadFailure(invalid)
	}
	out.profileList = profiles
	out.ConnectionVerified = true
	for _, info := range out.Profiles {
		if !info.Available {
			out.ConnectionVerified = false
			break
		}
	}
	// Swap atomically, invalidating queued requests while allowing active queries to finish.
	rt.mu.Lock()
	if err := ctx.Err(); err != nil {
		rt.mu.Unlock()
		return reloadResult{}, err
	}
	old := rt.pools
	for name := range rt.spec.Profiles {
		if _, ok := spec.Profiles[name]; !ok {
			out.Removed = append(out.Removed, name)
		}
	}
	rt.spec, rt.pools, rt.descriptions = spec, next, candidate.descriptions
	rt.revision, rt.poolErrors = candidate.revision, candidate.poolErrors
	if rt.expire != nil {
		rt.expire()
	}
	rt.active, rt.expire = context.WithCancel(context.Background())

	created = nil
	rt.mu.Unlock()
	// DB.Close prevents new checkouts. The pool releases borrowed connections when callers return them.
	var retired []*profilePool
	for name, db := range old {
		if next[name] != db {
			retired = append(retired, db)
		}
	}
	rt.retire(retired)
	slices.Sort(out.Removed)
	return out, nil
}

// 持有 reloadMu。先验证新池再替换，失败保留原池，不推进版本或取消其他请求。
func (rt *databaseRuntime) reconnect(ctx context.Context, name string, revision int) (reloadResult, error) {
	p, ok := rt.spec.Profiles[name]
	if !ok {
		return reloadResult{}, problem("POLICY", "PERMISSION_DENIED", "Profile unavailable or access denied.", "Stop and report the denied target.")
	}
	if revision != rt.revision {
		return reloadResult{}, configurationChanged
	}
	old := rt.pools[name]
	if old == nil {
		return reloadResult{}, rt.unavailable(name)
	}
	if old.busy() {
		return reloadResult{}, problem("POOL", "POOL_BUSY", "All connections are in use.", "Stop and report the busy state.")
	}

	fresh := openProfilePool(old.connector, p.MaxOpen)
	probeCtx, cancel := context.WithTimeout(ctx, p.ConnectTimeout)
	defer cancel()
	if failure := fresh.probe(probeCtx, true, nil); failure != nil {
		fresh.Close()
		return reloadResult{}, failure
	}
	rt.mu.Lock()
	if err := ctx.Err(); err != nil {
		rt.mu.Unlock()
		fresh.Close()
		return reloadResult{}, err
	}
	// 列举请求可能仍持有旧映射。
	rt.pools = maps.Clone(rt.pools)
	rt.pools[name] = fresh
	rt.mu.Unlock()
	rt.retire([]*profilePool{old})

	out := reloadResult{
		profileList: rt.snapshot(), Reconnected: name, ConnectionVerified: true,
		Added: []string{}, Updated: []string{}, Removed: []string{}, Unchanged: []string{},
		NextAction: "Keep the current revision. Never automatically retry writes or DDL with uncertain outcomes.",
	}
	for i := range out.Profiles {
		info := &out.Profiles[i]
		out.Unchanged = append(out.Unchanged, info.Name)
		if info.Name == name {
			info.Available = true
		} else if db := rt.pools[info.Name]; db == nil {
			info.Failure = rt.unavailable(info.Name)
		} else if known, failure := db.health.cached(); known {
			info.Available, info.Failure = failure == nil, failure
		} else {
			info.Status = "unknown"
		}
		out.ConnectionVerified = out.ConnectionVerified && info.Available
	}
	return out, nil
}

func (rt *databaseRuntime) retire(retired []*profilePool) {
	if len(retired) > 0 {
		rt.retiring.Add(1)
		rt.cleanup.Go(func() {
			defer rt.retiring.Add(-1)
			for _, db := range retired {
				db.Close()
			}
		})
	}
}

func (rt *databaseRuntime) execute(ctx context.Context, input executeInput) (*mcp.CallToolResult, error) {
	rt.mu.RLock()
	p, ok := rt.spec.Profiles[input.Profile]
	if !ok {
		rt.mu.RUnlock()
		return nil, problem("POLICY", "PERMISSION_DENIED", "Profile unavailable or access denied.", "Stop and report the denied target.")
	}
	if input.Revision != nil && *input.Revision != rt.revision {
		rt.mu.RUnlock()
		return nil, configurationChanged
	}
	db := rt.pools[input.Profile]
	if db == nil {
		err := rt.unavailable(input.Profile)
		rt.mu.RUnlock()
		return nil, err
	}
	target := queryTarget{pool: db, active: rt.active}
	rt.mu.RUnlock()
	return target.execute(ctx, p, input)
}
