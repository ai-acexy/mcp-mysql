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
	// Start with 52 random bits to leave room for increments within the JSON safe integer range.
	var seed [8]byte
	rand.Read(seed[:])
	initial := int(binary.BigEndian.Uint64(seed[:])>>12) + 1
	rt := &databaseRuntime{spec: spec, dbs: map[string]*profilePool{}, poolErrors: map[string]*diagnostic{}, revision: initial}
	rt.active, rt.expire = context.WithCancel(context.Background())
	for name, p := range spec.Profiles {
		rt.openPool(name, p)
	}
	return rt
}

// Keep a failed profile visible during startup and reload without using an old pool.
func (rt *databaseRuntime) openPool(name string, p config.Profile) *profilePool {
	db, err := pool(p)
	if err != nil {
		rt.poolErrors[name] = poolError(err)
		return nil
	}
	rt.dbs[name] = db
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

type tableGroup struct {
	Permissions []string            `json:"permissions"`
	Tables      map[string][]string `json:"tables"`
}

func groupedTables(rules config.TablePermissions) []tableGroup {
	var groups []tableGroup
	index := map[config.Permissions]int{}
	for _, db := range slices.Sorted(maps.Keys(rules)) {
		for _, name := range slices.Sorted(maps.Keys(rules[db])) {
			ops := rules[db][name]
			i, ok := index[ops]
			if !ok {
				i = len(groups)
				index[ops] = i
				groups = append(groups, tableGroup{ops.Names(), map[string][]string{}})
			}
			groups[i].Tables[db] = append(groups[i].Tables[db], name)
		}
	}
	return groups
}

type profileInfo struct {
	TablePermissions []tableGroup `json:"tablePermissions,omitempty"`
	Status           string       `json:"status,omitempty"`
	Available        bool         `json:"available"`
	Failure          *diagnostic  `json:"error,omitempty"`
	Name             string       `json:"name"`
	Description      string       `json:"description,omitempty"`
	Databases        []string     `json:"databases"`
	DefaultDatabase  string       `json:"defaultDatabase"`
	Permissions      []string     `json:"permissions"`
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
	out, _ := snapshot.probeProfiles(ctx, false)
	return out
}

var errProbeTimeout = errors.New("profile probe timeout")
var errListTimeout = errors.New("profile list timeout")
var probePending = problem("POOL", "PROBE_TIMEOUT", "The list deadline expired. Health is unknown.", "Check again later or verify the profile directly.")

// Probe only profiles visible under HTTP scope and permissions. Time pools independently and return them in alias order.
func (rt *databaseRuntime) probeProfiles(ctx context.Context, force bool) (profileList, *config.ValidationError) {
	spec := rt.spec
	if !force {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, 3*time.Second, errListTimeout)
		defer cancel()
	}

	out := profileList{Revision: rt.revision, ReloadSupported: spec.YAMLPath != "", Profiles: make([]profileInfo, len(spec.Profiles))}
	var probes sync.WaitGroup
	conflicts := make([]*config.ValidationError, len(out.Profiles))
	for i, name := range slices.Sorted(maps.Keys(spec.Profiles)) {
		p := spec.Profiles[name]
		info := &out.Profiles[i]
		*info = profileInfo{Name: name, Description: p.Description, Databases: p.Databases, DefaultDatabase: p.Database, Permissions: p.Allow.Names(), TablePermissions: groupedTables(p.TablePermissions)}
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
			// 只在重载可能冲突的配置时读取模式。连接故障仍按不可用处理，不能恢复旧凭据。
			if pending := spec.FoldConflicts(name); force && info.Failure == nil && pending != nil {
				var lower int
				if err := db.QueryRowContext(probeCtx, "SELECT @@lower_case_table_names").Scan(&lower); err != nil {
					info.Failure = databaseError("check table name mode", err)
					info.Failure.Message = "Could not check lower_case_table_names during reload. " + info.Failure.Message
				} else if lower == 1 || lower == 2 {
					conflicts[i] = pending
				} else if lower != 0 {
					info.Failure = problem("MYSQL", "MYSQL_SESSION_INVALID", "Unsupported MySQL name comparison mode.", "Check lower_case_table_names.")
				}
			}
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
	var invalid config.ValidationError
	for _, conflict := range conflicts {
		if conflict != nil {
			invalid.Merge(conflict)
		}
	}
	if len(invalid.Issues) != 0 {
		return profileList{}, &invalid
	}
	return out, nil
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
	// Only reload writes configuration. Prepare replacement pools while queries continue on the old configuration.
	if rt.dbs == nil {
		return reloadResult{}, problem("CONFIG", "RELOAD_FAILED", "Server is stopping.", "Reconnect before continuing.")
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
		// Reload certificates and keys even when their paths are unchanged because the files may have rotated.
		if same && rt.dbs[name] != nil && p.CAFile == "" && p.SSH == nil {
			next[name] = rt.dbs[name]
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
	// DB.Close prevents new checkouts. The pool releases borrowed connections when callers return them.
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

func (rt *databaseRuntime) execute(ctx context.Context, input statement) (*mcp.CallToolResult, error) {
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
	db := rt.dbs[input.Profile]
	if db == nil {
		err := rt.unavailable(input.Profile)
		rt.mu.RUnlock()
		return nil, err
	}
	target := queryTarget{pool: db, active: rt.active}
	rt.mu.RUnlock()
	return target.execute(ctx, p, input)
}

func newServer(rt *databaseRuntime) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "mysql-mcp", Version: version}, nil)
	s.AddReceivingMiddleware(limitToolCalls)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_database_profiles",
		Description: "Check authorized profiles, databases, permissions and revision on first use, after connection errors or CONFIGURATION_CHANGED, or when asked for status. Table permission groups replace default permissions for listed tables. Empty permissions deny access. Reuse the list between queries. Status may be cached for 30 seconds. Ping checks connectivity only. Unknown status is inconclusive. Check error.layer, code and hint.",
		// Only operator-configured profiles can be contacted, including during health checks.
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    true,
			DestructiveHint: new(false),
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, profileList, error) {
		out := rt.list(ctx)
		if err := ctx.Err(); err != nil {
			return toolFailure(err), profileList{}, nil
		}
		return nil, out, nil
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "sql_execute",
		Description: "Execute one MySQL statement. Use the exact profiles[].name and top-level revision from the latest list or reload. Revision is required for writes and DDL. Limit exploratory reads. Bind dynamic or untrusted values with ? and params. Returns columns, rows and truncated for queries, or affectedRows and optional lastInsertId for writes. Reads may reconnect once on connection failure. Never retry uncertain writes automatically.",
		// The same tool handles reads, writes and DDL, even when the current profiles are read-only.
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: new(true),
			IdempotentHint:  false,
			OpenWorldHint:   new(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input statement) (*mcp.CallToolResult, any, error) {
		res, err := rt.execute(ctx, input)
		if err != nil {
			return toolFailure(err), nil, nil
		}
		return res, nil, nil
	})
	if rt.spec.YAMLPath != "" {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "reload_database",
			Description: "Hot-reload database profiles from YAML only on user request, without restarting the agent. Report failures with issue locations, corrections and whether the previous configuration remains active. Do not retry automatically. Success applies the new revision even when individual connections are unavailable. Returns changes, the full authorized list with fresh status, and a new revision. If the response is lost, list profiles to confirm the active revision.",
			// Reload can revoke access and advances the revision even if the file is unchanged.
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:    false,
				DestructiveHint: new(true),
				IdempotentHint:  false,
				OpenWorldHint:   new(false),
			},
		}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, reloadResult, error) {
			out, err := rt.reload(ctx)
			if err != nil {
				return toolFailure(err), reloadResult{}, nil
			}
			return nil, out, nil
		})
	}
	return s
}
