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
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type databaseRuntime struct {
	mu         sync.RWMutex
	reloadMu   sync.Mutex
	retiring   atomic.Int32
	cleanup    sync.WaitGroup
	spec       config.Config
	dbs        map[string]*profilePool
	poolErrors map[string]*diagnostic
	revision   int
	active     context.Context
	expire     context.CancelFunc
}

func newRuntime(spec config.Config) *databaseRuntime {
	// 保留 52 位随机起点，为 JSON 安全整数范围内的递增留出余量。
	var seed [8]byte
	rand.Read(seed[:])
	initial := int(binary.BigEndian.Uint64(seed[:])>>12) + 1
	rt := &databaseRuntime{spec: spec, dbs: map[string]*profilePool{}, poolErrors: map[string]*diagnostic{}, revision: initial}
	rt.active, rt.expire = context.WithCancel(context.Background())
	for name, p := range spec.Profiles {
		// 可见范围以配置为准，单个连接池失败不能阻止注册和后续重载。
		if db, err := pool(p); err == nil {
			rt.dbs[name] = db
		} else {
			rt.poolErrors[name] = poolError(err)
		}
	}
	return rt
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
	old := rt.dbs
	rt.dbs = nil
	if rt.expire != nil {
		rt.expire()
	}
	rt.mu.Unlock()
	defer rt.cleanup.Wait()
	for _, db := range old {
		db.Close()
	}
}

type profileInfo struct {
	Status          string      `json:"status,omitempty"`
	Available       bool        `json:"available"`
	Failure         *diagnostic `json:"error,omitempty"`
	Name            string      `json:"name"`
	Description     string      `json:"description,omitempty"`
	Databases       []string    `json:"databases"`
	DefaultDatabase string      `json:"defaultDatabase"`
	Permissions     []string    `json:"permissions"`
}

type profileList struct {
	Revision        int           `json:"revision"`
	ReloadSupported bool          `json:"reloadSupported"`
	Profiles        []profileInfo `json:"profiles"`
}

func (rt *databaseRuntime) list(ctx context.Context) profileList {
	rt.mu.RLock()
	snapshot := databaseRuntime{spec: rt.spec, dbs: rt.dbs, poolErrors: rt.poolErrors, revision: rt.revision}
	rt.mu.RUnlock()
	return snapshot.probeProfiles(ctx, false)
}

var errProbeTimeout = errors.New("profile probe timeout")
var errListTimeout = errors.New("profile list timeout")
var probePending = problem("POOL", "PROBE_TIMEOUT", "The list deadline expired. Health is unknown.", "Check again later or verify the profile directly.")

// 只探测已经按 HTTP 范围和权限筛选的连接。每个池单独计时，按别名稳定返回。
func (rt *databaseRuntime) probeProfiles(ctx context.Context, force bool) profileList {
	spec := rt.spec
	if !force {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, 3*time.Second, errListTimeout)
		defer cancel()
	}

	out := profileList{Revision: rt.revision, ReloadSupported: spec.YAMLPath != "", Profiles: make([]profileInfo, len(spec.Profiles))}
	var probes sync.WaitGroup
	for i, name := range slices.Sorted(maps.Keys(spec.Profiles)) {
		p := spec.Profiles[name]
		info := &out.Profiles[i]
		*info = profileInfo{Name: name, Description: p.Description, Databases: p.Databases, DefaultDatabase: p.Database, Permissions: p.Allow.Names()}
		db := rt.dbs[name]
		if db == nil {
			info.Failure = rt.unavailable(name)
			continue
		}
		probes.Go(func() {
			timeout := p.ConnectTimeout
			if timeout <= 0 || db.Stats().Idle > 0 {
				timeout = 3 * time.Second
			}
			probeCtx, cancel := context.WithTimeoutCause(ctx, timeout, errProbeTimeout)
			defer cancel()
			info.Failure = db.probe(probeCtx, force)
			if info.Failure != nil && context.Cause(probeCtx) == errListTimeout {
				info.Failure = probePending
			}
			info.Available = info.Failure == nil
			if info.Failure == poolBusy || info.Failure == healthChanged || ctx.Err() != nil && info.Failure != nil {
				info.Status = "unknown"
			}
		})
	}
	probes.Wait()
	return out
}

type reloadResult struct {
	profileList
	Added              []string `json:"added"`
	Updated            []string `json:"updated"`
	Removed            []string `json:"removed"`
	Unchanged          []string `json:"unchanged"`
	ConnectionVerified bool     `json:"connectionVerified"`
	NextAction         string   `json:"nextAction"`
}

func (rt *databaseRuntime) reload(ctx context.Context) (reloadResult, error) {
	if !rt.reloadMu.TryLock() {
		return reloadResult{}, problem("CONFIG", "RELOAD_BUSY", "Another reload is in progress.", "Wait for it to finish.")
	}
	defer rt.reloadMu.Unlock()
	if rt.retiring.Load() >= 2 {
		return reloadResult{}, problem("CONFIG", "RELOAD_BUSY", "Previous pools are still draining.", "Check the active revision and retry later.")
	}
	if err := ctx.Err(); err != nil {
		return reloadResult{}, err
	}
	// 只有重载会写入配置。先准备候选池，切换前不影响旧配置上的查询。
	if rt.dbs == nil {
		return reloadResult{}, problem("CONFIG", "RELOAD_FAILED", "Server is stopping.", "Reconnect before continuing.")
	}
	spec, err := config.LoadYAML(rt.spec.YAMLPath)
	if err != nil {
		return reloadResult{}, problem("CONFIG", "RELOAD_FAILED", "Previous configuration remains active.", err.Error())
	}
	if !reflect.DeepEqual(spec.HTTP, rt.spec.HTTP) {
		return reloadResult{}, problem("CONFIG", "RESTART_REQUIRED", "Previous configuration remains active.", "Restart after transport or HTTP changes.")
	}
	out := reloadResult{Added: []string{}, Updated: []string{}, Removed: []string{}, Unchanged: []string{}, NextAction: "Use the returned profiles and revision directly for sql_execute. If the target is missing or unavailable, report it without switching profiles."}
	next := map[string]*profilePool{}
	candidate := databaseRuntime{spec: spec, dbs: next, poolErrors: map[string]*diagnostic{}, revision: rt.revision + 1}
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
		// 文件内容可能已轮换，即使路径不变也要重新加载证书和密钥。
		if same && rt.dbs[name] != nil && p.CAFile == "" && p.SSH == nil {
			next[name] = rt.dbs[name]
			continue
		}
		db, err := pool(p)
		if err != nil {
			candidate.poolErrors[name] = poolError(err)
			continue
		}
		created = append(created, db)
		next[name] = db
	}
	// 在写锁外探测候选池，失败的别名不能回退到旧权限或旧凭据。
	out.profileList = candidate.probeProfiles(ctx, true)
	out.ConnectionVerified = true
	for _, info := range out.Profiles {
		if !info.Available {
			out.ConnectionVerified = false
			break
		}
	}
	// 原子切换后新请求直接使用新配置。等待连接的请求失效，已进入执行阶段的专用连接仍可完成。
	rt.mu.Lock()
	if err := ctx.Err(); err != nil {
		rt.mu.Unlock()
		return reloadResult{}, err
	}
	old := rt.dbs
	for name := range rt.spec.Profiles {
		if _, ok := spec.Profiles[name]; !ok {
			out.Removed = append(out.Removed, name)
		}
	}
	rt.spec, rt.dbs = spec, next
	rt.revision, rt.poolErrors = candidate.revision, candidate.poolErrors
	if rt.expire != nil {
		rt.expire()
	}
	rt.active, rt.expire = context.WithCancel(context.Background())

	created = nil
	rt.mu.Unlock()
	// DB.Close 阻止新借用，已借出的连接由 database/sql 在归还时回收。
	var retired []*profilePool
	for name, db := range old {
		if next[name] != db {
			retired = append(retired, db)
		}
	}
	if len(retired) > 0 {
		rt.retiring.Add(1)
		rt.cleanup.Go(func() {
			defer rt.retiring.Add(-1)
			for _, db := range retired {
				db.Close()
			}
		})
	}
	slices.Sort(out.Removed)
	return out, nil
}

func (rt *databaseRuntime) execute(ctx context.Context, _ *mcp.CallToolRequest, input statement) (*mcp.CallToolResult, any, error) {
	rt.mu.RLock()
	p, ok := rt.spec.Profiles[input.Profile]
	if !ok {
		rt.mu.RUnlock()
		return nil, nil, problem("POLICY", "PERMISSION_DENIED", "Profile unavailable or access denied.", "Stop and report the denied target.")
	}
	if input.Revision != nil && *input.Revision != rt.revision {
		rt.mu.RUnlock()
		return nil, nil, configurationChanged
	}
	db := rt.dbs[input.Profile]
	if db == nil {
		err := rt.unavailable(input.Profile)
		rt.mu.RUnlock()
		return nil, nil, err
	}
	target := queryTarget{pool: db, active: rt.active}
	rt.mu.RUnlock()
	return target.execute(ctx, p, input)
}

func newServer(rt *databaseRuntime) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "mysql-mcp", Version: version}, nil)
	s.AddReceivingMiddleware(limitToolCalls)
	mcp.AddTool(s, &mcp.Tool{Name: "list_database_profiles", Description: "Check authorized profiles, databases, permissions and revision on first use, after connection errors or CONFIGURATION_CHANGED, or when asked for status. Reuse the list between queries. Status may be cached for 30 seconds. Ping checks connectivity only. Unknown status is inconclusive. Check error.layer, code and hint.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, profileList, error) {
		out := rt.list(ctx)
		if err := ctx.Err(); err != nil {
			return toolFailure(err), profileList{}, nil
		}
		return nil, out, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "sql_execute", Description: "Execute one MySQL statement. Use the exact profiles[].name and top-level revision from the latest list or reload. Revision is required for writes and DDL. Limit exploratory reads. Bind dynamic or untrusted values with ? and params. Returns columns, rows and truncated for queries, or affectedRows and optional lastInsertId for writes. Reads may reconnect once on connection failure. Never retry uncertain writes automatically."}, func(ctx context.Context, req *mcp.CallToolRequest, input statement) (*mcp.CallToolResult, any, error) {
		res, out, err := rt.execute(ctx, req, input)
		if err != nil {
			return toolFailure(err), nil, nil
		}
		return res, out, nil
	})
	if rt.spec.YAMLPath != "" {
		mcp.AddTool(s, &mcp.Tool{Name: "reload_database", Description: "Hot-reload database profiles from YAML only on user request, without restarting the agent. This may add, remove or update profiles and rebuild connections. Returns changes, the full authorized list with fresh status, and a new revision. If the response is lost, list profiles to confirm the active revision."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, reloadResult, error) {
			out, err := rt.reload(ctx)
			if err != nil {
				return toolFailure(err), reloadResult{}, nil
			}
			return nil, out, nil
		})
	}
	return s
}
