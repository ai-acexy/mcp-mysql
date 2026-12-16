package main

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxSQLCalls      = 16
	maxControlCalls  = 8
	maxArgumentBytes = 64 << 20
)

var serverBusy = problem("POOL", "SERVER_BUSY", "Tool call or byte budget exhausted.", "Wait for active calls to finish.")
var configurationChanged = problem("CONFIG", "CONFIGURATION_CHANGED", "Profile configuration changed.", "Call list_database_profiles and confirm the target before executing SQL.")

// Limit calls before the SDK decodes tool arguments. Reserve control slots so pool waits cannot block them.
func limitToolCalls(next mcp.MethodHandler) mcp.MethodHandler {
	var mu sync.Mutex
	var sqlCalls, controlCalls, bytes int
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		count, limit := &controlCalls, maxControlCalls
		if call.Params.Name == "sql_execute" {
			count, limit = &sqlCalls, maxSQLCalls
		}
		size := len(call.Params.Arguments)
		mu.Lock()
		if *count >= limit || size > maxArgumentBytes-bytes {
			mu.Unlock()
			return toolFailure(serverBusy), nil
		}
		*count++
		bytes += size
		mu.Unlock()
		defer func() {
			mu.Lock()
			*count--
			bytes -= size
			mu.Unlock()
		}()
		if carrier, ok := ctx.Value(httpRequestKey{}).(context.Context); ok {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(carrier, cancel)
			defer stop()
			if err := carrier.Err(); err != nil {
				return toolFailure(err), nil
			}
			return next(ctx, method, req)
		}
		return next(ctx, method, req)
	}
}
