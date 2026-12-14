package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type databaseRuntime struct {
	mu         sync.RWMutex
	reloadMu   sync.Mutex
	spec       config.Config
	dbs        map[string]*profilePool
	poolErrors map[string]error
	revision   int
}

func newRuntime(spec config.Config) *databaseRuntime {
	rt := &databaseRuntime{spec: spec, dbs: map[string]*profilePool{}, poolErrors: map[string]error{}, revision: 1}
	for name, p := range spec.Profiles {
		// 可见范围以配置为准，单个连接池失败不能阻止注册和后续重载。
		if db, err := pool(p); err == nil {
			rt.dbs[name] = db
		} else {
			rt.poolErrors[name] = poolError(p, err)
		}
	}
	return rt
}

func (rt *databaseRuntime) unavailable(name string) error {
	if err := rt.poolErrors[name]; err != nil {
		return err
	}
	return errors.New("PROFILE_UNAVAILABLE: connection pool is unavailable.")
}

func (rt *databaseRuntime) close() {
	rt.reloadMu.Lock()
	defer rt.reloadMu.Unlock()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, db := range rt.dbs {
		db.Close()
	}
	rt.dbs = nil
}

type profileInfo struct {
	Available       bool     `json:"available"`
	Reason          string   `json:"reason,omitempty"`
	Name            string   `json:"name"`
	Description     string   `json:"description,omitempty"`
	Databases       []string `json:"databases"`
	DefaultDatabase string   `json:"defaultDatabase"`
	Permissions     []string `json:"permissions"`
}

type profileList struct {
	Revision        int           `json:"revision"`
	ReloadSupported bool          `json:"reloadSupported"`
	Profiles        []profileInfo `json:"profiles"`
}

func (rt *databaseRuntime) list(ctx context.Context) profileList {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.probeProfiles(ctx, false)
}

var errProbeTimeout = errors.New("profile probe timeout")

// 只探测已经按 HTTP 范围和权限筛选的连接。所有探测共享超时，按别名稳定返回。
func (rt *databaseRuntime) probeProfiles(ctx context.Context, force bool) profileList {
	spec := rt.spec
	ctx, cancel := context.WithTimeoutCause(ctx, 3*time.Second, errProbeTimeout)
	defer cancel()
	out := profileList{Revision: rt.revision, ReloadSupported: spec.YAMLPath != "", Profiles: make([]profileInfo, len(spec.Profiles))}
	var probes sync.WaitGroup
	for i, name := range slices.Sorted(maps.Keys(spec.Profiles)) {
		p := spec.Profiles[name]
		info := &out.Profiles[i]
		*info = profileInfo{Name: name, Description: p.Description, Databases: p.Databases, DefaultDatabase: p.Database, Permissions: p.Allow.Names()}
		db := rt.dbs[name]
		if db == nil {
			info.Reason = rt.unavailable(name).Error()
			continue
		}
		probes.Go(func() {
			info.Reason = db.probe(ctx, force)
			info.Available = info.Reason == ""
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
		return reloadResult{}, errors.New("RELOAD_BUSY: another reload is in progress")
	}
	defer rt.reloadMu.Unlock()
	if err := ctx.Err(); err != nil {
		return reloadResult{}, err
	}
	// 只有重载会写入配置。先准备候选池，切换前不影响旧配置上的查询。
	if rt.dbs == nil {
		return reloadResult{}, errors.New("RELOAD_FAILED: server is stopping")
	}
	spec, err := config.LoadYAML(rt.spec.YAMLPath)
	if err != nil {
		return reloadResult{}, fmt.Errorf("RELOAD_FAILED: %w. Previous configuration remains active.", err)
	}
	if !reflect.DeepEqual(spec.HTTP, rt.spec.HTTP) {
		return reloadResult{}, errors.New("RESTART_REQUIRED: transport or HTTP settings changed. Previous configuration remains active.")
	}
	out := reloadResult{Added: []string{}, Updated: []string{}, Removed: []string{}, Unchanged: []string{}, NextAction: "Use the returned profiles and revision directly for sql_execute. If the target is missing or unavailable, report it without switching profiles."}
	next := map[string]*profilePool{}
	candidate := databaseRuntime{spec: spec, dbs: next, poolErrors: map[string]error{}, revision: rt.revision + 1}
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
			candidate.poolErrors[name] = poolError(p, err)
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
	// 等待正在执行的语句完成，避免旧授权与新连接池交叉使用。
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if err := ctx.Err(); err != nil {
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

	created = nil
	for name, db := range old {
		if next[name] != db {
			db.Close()
		}
	}
	slices.Sort(out.Removed)
	return out, nil
}

func (rt *databaseRuntime) execute(ctx context.Context, _ *mcp.CallToolRequest, input statement) (*mcp.CallToolResult, any, error) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	p, ok := rt.spec.Profiles[input.Profile]
	if !ok {
		return nil, nil, errors.New("PERMISSION_DENIED: profile is unavailable or access is denied. Stop and report the denied target.")
	}
	if input.Revision != nil && *input.Revision != rt.revision {
		return nil, nil, errors.New("CONFIGURATION_CHANGED: call list_database_profiles and confirm the target before executing SQL.")
	}
	if rt.dbs[input.Profile] == nil {
		return nil, nil, rt.unavailable(input.Profile)
	}
	return execute(ctx, rt.dbs[input.Profile].DB, p, input)
}

func newServer(rt *databaseRuntime) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "mysql-mcp", Version: version}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "list_database_profiles", Description: "Check authorized profiles, databases, permissions and revision on first use, after connection errors or CONFIGURATION_CHANGED, or when asked for status. Reuse the list between queries. Availability and failure reasons may be cached for 30 seconds.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, profileList, error) {
		return nil, rt.list(ctx), ctx.Err()
	})
	mcp.AddTool(s, &mcp.Tool{Name: "sql_execute", Description: "Execute one MySQL statement on the requested profile. Set profile to its exact profiles[].name and use the top-level revision from the latest list or reload. Returns columns, rows and truncated for queries, or affectedRows and optional lastInsertId for writes. Never retry uncertain writes automatically."}, rt.execute)
	if rt.spec.YAMLPath != "" {
		mcp.AddTool(s, &mcp.Tool{Name: "reload_database", Description: "Hot-reload database profiles from YAML only on user request, without restarting the agent. This may add, remove or update profiles and rebuild connections. Returns changes, the full authorized list with fresh status, and a new revision."}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, reloadResult, error) {
			out, err := rt.reload(ctx)
			return nil, out, err
		})
	}
	return s
}
