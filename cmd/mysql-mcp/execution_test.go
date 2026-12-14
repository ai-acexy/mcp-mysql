package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/go-sql-driver/mysql"
)

type countingConnector struct {
	driver.Connector
	session *countingSession
}

func (c countingConnector) Connect(context.Context) (driver.Conn, error) { return c.session, nil }

type countingSession struct {
	idleTestSession
	calls []string
	fail  bool
}

func (c *countingSession) QueryContext(ctx context.Context, sql string, _ []driver.NamedValue) (driver.Rows, error) {
	c.calls = append(c.calls, sql)
	if c.fail {
		return nil, io.EOF
	}
	if strings.HasPrefix(sql, "SELECT @@SESSION.sql_mode,") {
		return &oneRow{values: []driver.Value{"", "d", "utf8mb4", "utf8mb4", "8.0.0", "1"}}, nil
	}
	return &oneRow{values: []driver.Value{int64(1), nil, []byte{255}}}, nil
}

type oneRow struct{ values []driver.Value }

func (r *oneRow) Columns() []string { return make([]string, len(r.values)) }
func (r *oneRow) Close() error      { return nil }
func (r *oneRow) Next(dst []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dst, r.values)
	r.values = nil
	return nil
}

func TestExecutionRoundTrips(t *testing.T) {
	s := &countingSession{}
	db := &profilePool{}
	db.DB = sql.OpenDB(keepAliveConnector{Connector: countingConnector{session: s}, health: &db.health})
	defer db.Close()
	p := config.Profile{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true}, QueryTimeout: time.Second, MaxRows: 10, MaxBytes: 256}
	stmt := statement{SQL: "SELECT * FROM a JOIN b ON a.id=b.id JOIN c ON b.id=c.id"}
	for i := 0; i < 2; i++ {
		raw, err := runQuery(t.Context(), db.DB, p, stmt)
		if err != nil || !json.Valid(raw) || !strings.Contains(string(raw), `["1",null,{"base64":"/w=="}]`) {
			t.Fatalf("result %s %v", raw, err)
		}
		p.MaxBytes = len(raw)
	}
	if len(s.calls) != 3 || s.calls[1] != stmt.SQL || s.calls[2] != stmt.SQL {
		t.Fatalf("unexpected database calls %v", s.calls)
	}
	p.MaxBytes--
	raw, err := runQuery(t.Context(), db.DB, p, stmt)
	if err != nil || !json.Valid(raw) || !strings.Contains(string(raw), `"rows":[],"truncated":true`) {
		t.Fatal("budget", string(raw), err)
	}
	db.health.record(nil)
	s.fail = true
	_, _, err = execute(t.Context(), db, p, stmt)
	if !connectionFailure(err) || !db.health.expires.IsZero() {
		t.Fatal("stale cache", err)
	}
}

func TestPrecheckAndLargeCell(t *testing.T) {
	p := config.Profile{Allow: config.Permissions{Update: true}, QueryTimeout: time.Second}
	for stmt, want := range map[string]string{"UPDATE items SET n=1": "REVISION_REQUIRED", "DELETE FROM items": "PERMISSION_DENIED", "SELECT 1": "PERMISSION_DENIED"} {
		_, err := runQuery(t.Context(), nil, p, statement{SQL: stmt})
		if err == nil || toolDiagnostic(err).Code != want {
			t.Fatal(stmt, err)
		}
	}
	var value any
	left := 64
	cell := resultCell{&value, &left}
	if err := cell.Scan(make([]byte, 1024)); err != nil || value != nil || left >= 0 {
		t.Fatal("oversized cell copied")
	}
}

func BenchmarkOversizeCell(b *testing.B) {
	var value any
	var budget int
	cell := resultCell{&value, &budget}
	var src any = make([]byte, 1<<20)
	b.ReportAllocs()
	for b.Loop() {
		budget = 512 << 10
		cell.Scan(src)
	}
}

type retryConnector struct {
	driver.Connector
	stage                     string
	failure                   error
	permanent                 bool
	connects, queries, writes int
	deadline                  time.Time
}

func (c *retryConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.connects++
	deadline, _ := ctx.Deadline()
	if c.connects == 1 {
		c.deadline = deadline
	} else if !deadline.Equal(c.deadline) {
		return nil, errors.New("query deadline changed")
	}
	if c.stage == "connect" && (c.permanent || c.connects == 1) {
		return nil, c.failure
	}
	return &retrySession{owner: c}, nil
}

type retrySession struct {
	countingSession
	owner *retryConnector
}

func (s *retrySession) QueryContext(ctx context.Context, sql string, args []driver.NamedValue) (driver.Rows, error) {
	c := s.owner
	stage := "query"
	if strings.HasPrefix(sql, "SELECT @@SESSION.") {
		stage = "session"
	} else {
		c.queries++
	}
	if c.permanent || c.connects == 1 {
		if c.stage == stage {
			return nil, c.failure
		}
		if c.stage == "rows" && stage == "query" {
			return &brokenRows{oneRow{values: []driver.Value{"partial"}}}, nil
		}
	}
	return s.countingSession.QueryContext(ctx, sql, args)
}

type brokenRows struct{ oneRow }

func (r *brokenRows) Next(dst []driver.Value) error {
	if r.values == nil {
		return io.ErrUnexpectedEOF
	}
	return r.oneRow.Next(dst)
}

func (s *retrySession) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	s.owner.writes++
	return nil, io.EOF
}

func TestReadReconnect(t *testing.T) {
	p := config.Profile{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true, Update: true, DDL: true}, QueryTimeout: time.Second, MaxRows: 10, MaxBytes: 256}
	for _, tc := range []struct {
		stage, sql                   string
		failure                      error
		permanent                    bool
		connections, queries, writes int
		code                         string
	}{
		{"connect", "SELECT 1", syscall.ECONNREFUSED, false, 2, 1, 0, ""},
		{"session", "SHOW TABLES", io.EOF, false, 2, 1, 0, ""},
		{"query", "SELECT 1", driver.ErrBadConn, false, 2, 2, 0, ""},
		{"rows", "SELECT 1", nil, false, 2, 2, 0, ""},
		{"query", "SELECT 1", io.EOF, true, 2, 2, 0, "CONNECTION_LOST"},
		{"connect", "SELECT 1", syscall.ECONNREFUSED, true, 2, 0, 0, "CONNECTION_FAILED"},
		{"connect", "SELECT 1", &mysql.MySQLError{Number: 1045}, false, 1, 0, 0, "MYSQL_AUTH_FAILED"},
		{"query", "SELECT 1", &mysql.MySQLError{Number: 1064}, false, 1, 1, 0, "SQL_SYNTAX_ERROR"},
		{"query", "SELECT 1", context.DeadlineExceeded, false, 1, 1, 0, "QUERY_TIMEOUT"},
		{"query", "SELECT 1", context.Canceled, false, 1, 1, 0, "CANCELLED"},
		{"connect", "UPDATE a SET n=1", io.EOF, false, 1, 0, 0, "CONNECTION_LOST"},
		{"session", "CREATE TABLE a (n INT)", io.EOF, false, 1, 0, 0, "CONNECTION_LOST"},
		{"write", "UPDATE a SET n=1", nil, false, 1, 0, 1, "CONNECTION_LOST"},
		{"write", "CREATE TABLE a (n INT)", nil, false, 1, 0, 1, "CONNECTION_LOST"},
	} {
		t.Run(tc.stage+"_"+tc.code, func(t *testing.T) {
			c := &retryConnector{stage: tc.stage, failure: tc.failure, permanent: tc.permanent}
			db := sql.OpenDB(keepAliveConnector{Connector: c, health: &poolHealth{}})
			defer db.Close()
			revision := 1
			raw, err := runQuery(t.Context(), db, p, statement{SQL: tc.sql, Revision: &revision})
			if c.connects != tc.connections || c.queries != tc.queries || c.writes != tc.writes {
				t.Fatalf("connects=%d queries=%d writes=%d err=%v", c.connects, c.queries, c.writes, err)
			}
			if tc.code == "" {
				if err != nil || !json.Valid(raw) || strings.Contains(string(raw), "partial") {
					t.Fatal(string(raw), err)
				}
			} else if d := toolDiagnostic(err); d.Code != tc.code || d.RetryCount != tc.connections-1 || d.OutcomeUnknown != (tc.writes > 0) {
				t.Fatalf("unexpected diagnostic %+v", d)
			}
		})
	}
}
