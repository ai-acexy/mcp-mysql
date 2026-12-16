package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/ai-acexy/mcp-mysql/internal/query"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type statement struct {
	Profile  string   `json:"profile" jsonschema:"Exact profiles[].name of the requested available environment. Never substitute a database name or another profile."`
	Revision *int     `json:"revision,omitempty" jsonschema:"Required for writes and DDL. Use the revision from the latest list or reload."`
	SQL      string   `json:"sql" jsonschema:"One authorized MySQL statement"`
	Params   []string `json:"params,omitempty" jsonschema:"Optional string values for unquoted ? placeholders in SQL order. Omit for static SQL."`
}

type queryTarget struct {
	pool   *profilePool
	active context.Context
}

func (g queryTarget) check(ctx context.Context) error {
	if g.active != nil && g.active.Err() != nil {
		return configurationChanged
	}
	return ctx.Err()
}

// Bind only the pool wait to the current configuration so a reload leaves running SQL alone.
func (g queryTarget) borrow(ctx context.Context) (*sql.Conn, error) {
	if err := g.check(ctx); err != nil {
		return nil, err
	}
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	if g.active != nil {
		stop := context.AfterFunc(g.active, cancel)
		defer stop()
	}
	conn, err := g.pool.Conn(wait)
	if g.active != nil && g.active.Err() != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, configurationChanged
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && g.pool.busy() {
			return nil, poolBusy
		}
		return nil, databaseError("connection", err)
	}
	return conn, nil
}

func (g queryTarget) execute(ctx context.Context, p config.Profile, input statement) (*mcp.CallToolResult, error) {
	data, err := g.runQuery(ctx, p, input)
	if err == nil {
		g.pool.health.update(true)
	} else if connectionFailure(err) {
		g.pool.health.update(false)
	}
	if err != nil {
		return nil, err
	}
	if len(data) > p.MaxBytes {
		return nil, resultError("Response exceeds budget.")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil
}

// Consume the driver buffer in Scan before database/sql copies a large field.
// The byte slice is valid only during this callback.
type resultCell struct {
	value     *any
	remaining *int
}

func (c resultCell) Scan(src any) error {
	if *c.remaining < 0 {
		return nil
	}
	switch x := src.(type) {
	case []byte:
		*c.remaining -= len(x) + 2
		if *c.remaining < 0 {
			return nil
		}
		if utf8.Valid(x) {
			// Account for JSON escaping before copying or encoding a large field.
			for i, b := range x {
				switch b {
				case '"', '\\', '\b', '\f', '\n', '\r', '\t':
					*c.remaining--
				case '<', '>', '&':
					*c.remaining -= 5
				default:
					if b < 0x20 {
						*c.remaining -= 5
					} else if b == 0xe2 && i+2 < len(x) && x[i+1] == 0x80 && (x[i+2] == 0xa8 || x[i+2] == 0xa9) {
						*c.remaining -= 3
					}
				}
				if *c.remaining < 0 {
					return nil
				}
			}
			*c.value = string(x)
		} else {
			*c.remaining -= base64.StdEncoding.EncodedLen(len(x)) + 11 - len(x)
			if *c.remaining >= 0 {
				*c.value = map[string]string{"base64": base64.StdEncoding.EncodeToString(x)}
			}
		}
	case int64, uint64:
		*c.value = fmt.Sprint(x)
	default:
		*c.value = src
	}
	return nil
}

func (g queryTarget) runQuery(ctx context.Context, p config.Profile, input statement) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, p.QueryTimeout)
	defer cancel()

	if len(input.Params) > 128 {
		return nil, problem("SQL", "INVALID_PARAMS", "Too many parameters.", "Supply at most 128 parameters.")
	}
	values := make([]any, len(input.Params))
	for i, p := range input.Params {
		if len(p) > 64<<10 {
			return nil, problem("SQL", "INVALID_PARAMS", "Parameter exceeds 64 KiB.", "Reduce the parameter size.")
		}
		values[i] = p
	}
	if err := query.CheckRequest(input.SQL, p, input.Revision != nil); err != nil {
		return nil, err
	}
	result, err := g.runQueryOnce(ctx, p, input, values, false)
	var d *diagnostic
	if err == nil || ctx.Err() != nil || !errors.As(err, &d) || d.OutcomeUnknown || !d.transientConnection() {
		return result, err
	}
	// A failed connection has no session mode. Retry only reads authorized under the default mode.
	// Recheck the new session's actual mode and never replay a write.
	if d.connectFailed {
		plan, checkErr := query.Authorize(input.SQL, "", p, input.Params...)
		if checkErr != nil || plan.Write || plan.DDL || ctx.Err() != nil {
			return nil, err
		}
	}
	result, err = g.runQueryOnce(ctx, p, input, values, true)
	if err != nil {
		// Copy shared diagnostics such as pool-busy errors before updating them.
		failure := *toolDiagnostic(err)
		failure.RetryCount = 1
		return nil, &failure
	}
	return result, nil
}

func (g queryTarget) runQueryOnce(ctx context.Context, p config.Profile, input statement, values []any, retry bool) ([]byte, error) {
	conn, err := g.borrow(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var wire *wireHandle
	if err := conn.Raw(func(c any) error { wire = c.(*sessionConn).wire; return nil }); err != nil {
		return nil, err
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
	mode, err := sessionMode(ctx, conn, p.Database)
	if err != nil {
		discard(conn)
		return nil, err
	}
	plan, err := query.Authorize(input.SQL, mode, p, input.Params...)
	if err != nil {
		return nil, err
	}
	// Every attempt must pass the final revision check after authorization before executing.
	if err := g.check(ctx); err != nil {
		return nil, err
	}
	if plan.Write || plan.DDL {
		if retry {
			return nil, problem("POLICY", "PERMISSION_DENIED", "Only reads can be retried.", "Check the target session mode.")
		}
		if input.Revision == nil {
			return nil, query.RevisionRequired
		}
		if p.MaxBytes < 96 {
			return nil, resultError("Write result budget too small.")
		}
		return mutate(ctx, conn, input.SQL, values)
	}
	return readQuery(ctx, conn, wire, p, input.SQL, values)
}

func readQuery(ctx context.Context, conn *sql.Conn, wire *wireHandle, p config.Profile, statement string, values []any) ([]byte, error) {
	queryCtx, stop := context.WithCancel(ctx)
	defer stop()
	rows, err := conn.QueryContext(queryCtx, statement, values...)
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		d := databaseError("query", err)
		if d.transientConnection() {
			discard(conn)
		}
		return nil, d
	}
	complete := false
	defer func() {
		if !complete {
			wire.abort()
			stop()
		}
		rows.Close()
		if !complete {
			discard(conn)
		}
	}()
	columns, err := rows.Columns()
	if err != nil {
		return nil, databaseError("result metadata", err)
	}

	header, err := json.Marshal(columns)
	const prefix = `{"columns":`
	const middle = `,"rows":[`
	const tail = `],"truncated":false}`
	if err != nil || len(header)+len(prefix)+len(middle)+len(tail) > p.MaxBytes {
		return nil, resultError("Column metadata exceeds the result budget.")
	}
	buf := append([]byte(prefix), header...)
	buf = append(buf, middle...)
	truncated := func() ([]byte, error) {
		return append(buf, `],"truncated":true}`...), nil
	}
	data := make([]any, len(columns))
	ptr := make([]any, len(columns))
	var budget int
	for i := range data {
		ptr[i] = resultCell{&data[i], &budget}
	}
	count := 0
	for rows.Next() {
		if count >= p.MaxRows {
			return truncated()
		}
		remaining := p.MaxBytes - len(buf) - len(tail)
		if count > 0 {
			remaining--
		}
		budget = remaining - 1 - len(columns)
		if err := rows.Scan(ptr...); err != nil {
			return nil, databaseError("scan row", err)
		}
		if budget < 0 {
			return truncated()
		}
		b, err := json.Marshal(data)
		if err != nil {
			return nil, resultError("Cannot encode the result row.")
		}
		if len(b) > remaining {
			return truncated()
		}
		if count > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, b...)
		count++
	}
	if err := rows.Err(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, databaseError("read result", err)
	}
	complete = true
	return append(buf, tail...), nil
}
