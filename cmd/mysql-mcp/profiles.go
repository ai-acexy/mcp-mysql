package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
)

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
	snapshot := databaseRuntime{spec: rt.spec, pools: rt.pools, poolErrors: rt.poolErrors, revision: rt.revision}
	rt.mu.RUnlock()
	out, _ := snapshot.probeProfiles(ctx, false)
	return out
}

var errProbeTimeout = errors.New("profile probe timeout")
var errListTimeout = errors.New("profile list timeout")
var probePending = problem("POOL", "PROBE_TIMEOUT", "The list deadline expired. Health is unknown.", "Check again later or verify the profile directly.")

func (p *profilePool) checkTableMode(ctx context.Context) (bool, *diagnostic) {
	var lower int
	if err := p.QueryRowContext(ctx, "SELECT @@lower_case_table_names").Scan(&lower); err != nil {
		d := databaseError("check table name mode", err)
		d.Message = "Could not check lower_case_table_names during reload. " + d.Message
		return false, d
	}
	switch lower {
	case 0:
		return false, nil
	case 1, 2:
		return true, nil
	default:
		return false, problem("MYSQL", "MYSQL_SESSION_INVALID", "Unsupported MySQL name comparison mode.", "Check lower_case_table_names.")
	}
}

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
		db := rt.pools[name]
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
			var afterPing func() *diagnostic
			// 只在重载可能冲突的配置时读取模式。连接故障仍按不可用处理，不能恢复旧凭据。
			if pending := spec.FoldConflicts(name); force && pending != nil {
				afterPing = func() *diagnostic {
					folded, failure := db.checkTableMode(probeCtx)
					if folded {
						conflicts[i] = pending
					}
					return failure
				}
			}
			info.Failure = db.probe(probeCtx, force, afterPing)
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
