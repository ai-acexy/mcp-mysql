package main

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/ai-acexy/mcp-mysql/internal/query"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type executeInput struct {
	Profile  string   `json:"profile" jsonschema:"Exact profiles[].name of the requested available environment. Never substitute a database name or another profile."`
	Revision *int     `json:"revision,omitempty" jsonschema:"Required for writes and DDL. Use the revision from the latest list or reload."`
	SQL      string   `json:"sql" jsonschema:"One complete MySQL statement. Literal values are allowed."`
	Params   []string `json:"params,omitempty" jsonschema:"Omit when SQL has no placeholders. Otherwise supply one string per unquoted ? placeholder in SQL order."`
}

type queryTarget struct {
	pool   *profilePool
	active context.Context
}

func (t queryTarget) check(ctx context.Context) error {
	if t.active != nil && t.active.Err() != nil {
		return configurationChanged
	}
	return ctx.Err()
}

// Bind only the pool wait to the current configuration so a reload leaves running SQL alone.
func (t queryTarget) borrow(ctx context.Context) (*sql.Conn, error) {
	if err := t.check(ctx); err != nil {
		return nil, err
	}
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	if t.active != nil {
		stop := context.AfterFunc(t.active, cancel)
		defer stop()
	}
	conn, err := t.pool.Conn(wait)
	if t.active != nil && t.active.Err() != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, configurationChanged
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && t.pool.busy() {
			return nil, poolBusy
		}
		return nil, databaseError("connection", err)
	}
	return conn, nil
}

func (t queryTarget) execute(ctx context.Context, p config.Profile, input executeInput) (*mcp.CallToolResult, error) {
	data, err := t.runQuery(ctx, p, input)
	if err == nil {
		t.pool.health.update(true)
	} else if connectionFailure(err) {
		t.pool.health.update(false)
	}
	if err != nil {
		return nil, err
	}
	if len(data) > p.MaxBytes {
		return nil, resultError("Response exceeds budget.")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: data}}}, nil
}

func (t queryTarget) runQuery(ctx context.Context, p config.Profile, input executeInput) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.QueryTimeout)
	defer cancel()

	if len(input.Params) > 128 {
		return "", problem("SQL", "INVALID_PARAMS", "Too many parameters.", "Supply at most 128 parameters.")
	}
	values := make([]any, len(input.Params))
	for i, param := range input.Params {
		if len(param) > 64<<10 {
			return "", problem("SQL", "INVALID_PARAMS", "Parameter exceeds 64 KiB.", "Reduce the parameter size.")
		}
		values[i] = param
	}
	if err := query.CheckRequest(input.SQL, p.Policy, input.Revision != nil); err != nil {
		return "", err
	}
	result, err := t.runQueryOnce(ctx, p, input, values, false)
	var d *diagnostic
	if err == nil || ctx.Err() != nil || !errors.As(err, &d) || d.OutcomeUnknown || !d.transientConnection() {
		return result, err
	}
	// A failed connection has no session mode. Retry only reads authorized under the default mode.
	// Recheck the new session's actual mode and never replay a write.
	if d.connectFailed {
		plan, checkErr := query.Authorize(input.SQL, "", p.Policy, input.Params...)
		if checkErr != nil || plan != query.Read || ctx.Err() != nil {
			return "", err
		}
	}
	result, err = t.runQueryOnce(ctx, p, input, values, true)
	if err != nil {
		// Copy shared diagnostics such as pool-busy errors before updating them.
		failure := *toolDiagnostic(err)
		failure.RetryCount = 1
		return "", &failure
	}
	return result, nil
}

func (t queryTarget) runQueryOnce(ctx context.Context, p config.Profile, input executeInput, values []any, retry bool) (string, error) {
	conn, err := t.borrow(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	var wire *wireHandle
	if err := conn.Raw(func(c any) error { wire = c.(*sessionConn).wire; return nil }); err != nil {
		return "", err
	}
	// Keep cancellation active while the driver closes rows, drains results or closes SSH channels.
	done := make(chan struct{})
	stopAbort := context.AfterFunc(ctx, func() { defer close(done); wire.abort() })
	defer func() {
		if !stopAbort() {
			<-done
			discard(conn)
		}
	}()
	mode, err := sessionMode(ctx, conn, &p.Policy)
	if err != nil {
		discard(conn)
		return "", err
	}
	plan, err := query.Authorize(input.SQL, mode, p.Policy, input.Params...)
	if err != nil {
		return "", err
	}
	// Every attempt must pass the final revision check after authorization before executing.
	if err := t.check(ctx); err != nil {
		return "", err
	}
	switch plan {
	case query.Read:
		return readQuery(ctx, conn, wire, p, input.SQL, values)
	case query.Write, query.DDL:
		if retry {
			return "", problem("POLICY", "PERMISSION_DENIED", "Only reads can be retried.", "Check the target session mode.")
		}
		if input.Revision == nil {
			return "", query.RevisionRequired
		}
		if p.MaxBytes < 96 {
			return "", resultError("Write result budget too small.")
		}
		return executeMutation(ctx, conn, input.SQL, values)
	default:
		return "", problem("SQL", "SQL_UNSUPPORTED", "Unknown execution plan.", "Stop and report the unsupported statement.")
	}
}
