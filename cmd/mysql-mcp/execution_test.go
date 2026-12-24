package main

import (
	"bytes"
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
	session mysqlSession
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
	db.DB = sql.OpenDB(sessionConnector{Connector: countingConnector{session: s}})
	defer db.Close()
	gate := queryTarget{pool: db}
	p := config.Profile{Policy: config.Policy{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true}}, QueryTimeout: time.Second, MaxOpen: 1, MaxRows: 10, MaxBytes: 256}
	stmt := executeInput{SQL: "SELECT * FROM a JOIN b ON a.id=b.id JOIN c ON b.id=c.id"}
	for i := 0; i < 2; i++ {
		raw, err := gate.runQuery(t.Context(), p, stmt)
		if err != nil || !json.Valid([]byte(raw)) || !strings.Contains(raw, `["1",null,{"base64":"/w=="}]`) {
			t.Fatalf("result %s %v", raw, err)
		}
		p.MaxBytes = len(raw)
	}
	if len(s.calls) != 3 || s.calls[1] != stmt.SQL || s.calls[2] != stmt.SQL {
		t.Fatalf("unexpected database calls %v", s.calls)
	}
	p.MaxBytes--
	raw, err := gate.runQuery(t.Context(), p, stmt)
	if err != nil || !json.Valid([]byte(raw)) || !strings.Contains(raw, `"rows":[],"truncated":true`) {
		t.Fatal("budget", raw, err)
	}
	db.health.update(true)
	s.fail = true
	_, err = gate.execute(t.Context(), p, stmt)
	if !connectionFailure(err) || !db.health.expires.IsZero() {
		t.Fatal("stale cache", err)
	}
}

func TestPrecheckBeforeBorrow(t *testing.T) {
	p := config.Profile{Policy: config.Policy{Allow: config.Permissions{Update: true}}, QueryTimeout: time.Second}
	for stmt, want := range map[string]string{"UPDATE items SET n=1": "REVISION_REQUIRED", "DELETE FROM items": "PERMISSION_DENIED", "SELECT 1": "PERMISSION_DENIED"} {
		_, err := (queryTarget{}).runQuery(t.Context(), p, executeInput{SQL: stmt})
		if err == nil || toolDiagnostic(err).Code != want {
			t.Fatal(stmt, err)
		}
	}
}

func TestOversizedCell(t *testing.T) {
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

func TestEscapedCellBudget(t *testing.T) {
	for _, value := range []string{"abc甲", "\x00\b\f\n\r\t\"\\", "<>&\u2028\u2029", strings.Repeat("&", 1<<16)} {
		raw, _ := json.Marshal(value)
		for _, delta := range []int{-1, 0} {
			left := len(raw) + delta
			var got any
			cell := resultCell{&got, &left}
			if err := cell.Scan([]byte(value)); err != nil || left != delta || delta < 0 && got != nil || delta == 0 && got != value {
				t.Fatalf("length %d, remaining %d, delta %d", len(value), left, delta)
			}
		}
	}
}

// Start with a buffered row to measure scanning, truncation and MCP encoding without network or packet reads.
type largeRowSession struct {
	countingSession
	data []byte
}

func (s *largeRowSession) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &oneRow{values: []driver.Value{s.data}}, nil
}

func TestTransportBudget(t *testing.T) {
	// 原始结果小于 32 MiB，外层 JSON 的二次转义会超过 SDK 默认帧大小。
	data := bytes.Repeat([]byte{'"'}, 4<<20)
	db := &profilePool{DB: sql.OpenDB(largeRowConnector{data: data})}
	defer db.Close()
	p := config.Profile{Policy: config.Policy{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true}}, MaxRows: 1, MaxBytes: 32 << 20, QueryTimeout: 10 * time.Second}
	raw, err := (queryTarget{pool: db}).runQuery(t.Context(), p, executeInput{SQL: "SELECT v FROM t"})
	if err != nil || !json.Valid([]byte(raw)) || !strings.Contains(raw, `"rows":[],"truncated":true`) {
		t.Fatal("escaped row exceeded transport limit", err)
	}
	for _, delta := range []int{-1, 0} {
		value := []string{"中文\n\t<>&\u2028\"\\"}
		row, _ := json.Marshal(value)
		text, _ := json.Marshal(string(row))
		var buf strings.Builder
		w := rowWriter{buf: &buf, remaining: len(row), checkWire: true, wireLeft: len(text) - 2 + delta}
		err := json.NewEncoder(&w).Encode(value)
		if delta < 0 && (err != errRowTooLarge || buf.Len() != 0) || delta == 0 && (err != nil || w.wireLeft != 0 || buf.String() != string(row)) {
			t.Fatal("wire budget boundary", delta, err)
		}
	}
}

func BenchmarkLargeRowResponse(b *testing.B) {
	for _, tc := range []struct {
		name, text string
		size       int
		truncated  bool
	}{{"fits", "a", 480 << 10, false}, {"escaped", "&", 480 << 10, true}, {"oversized", "a", 8 << 20, true}} {
		b.Run(tc.name, func(b *testing.B) {
			data := []byte(strings.Repeat(tc.text, tc.size))
			db := &profilePool{}
			db.DB = sql.OpenDB(largeRowConnector{data: data})
			defer db.Close()
			g := queryTarget{pool: db}
			p := config.Profile{Policy: config.Policy{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true}}, QueryTimeout: time.Second, MaxOpen: 1, MaxRows: 1, MaxBytes: 512 << 10}
			b.ReportAllocs()
			for b.Loop() {
				result, err := g.execute(b.Context(), p, executeInput{SQL: "SELECT v FROM t"})
				if err != nil {
					b.Fatal(err)
				}
				encoded, err := json.Marshal(result)
				if err != nil || bytes.Contains(encoded, []byte(`\"truncated\":true`)) != tc.truncated {
					b.Fatal(err, len(encoded))
				}
			}
		})
	}
}

type largeRowConnector struct {
	driver.Connector
	data []byte
}

func (c largeRowConnector) Connect(context.Context) (driver.Conn, error) {
	return &sessionConn{mysqlSession: &largeRowSession{data: c.data}, initialized: true}, nil
}

type writeResult struct {
	id    int64
	idErr error
}

func (r writeResult) RowsAffected() (int64, error) { return 1, nil }
func (r writeResult) LastInsertId() (int64, error) { return r.id, r.idErr }

type writeSession struct {
	countingSession
	result writeResult
	err    error
}

func (s *writeSession) ExecContext(_ context.Context, sql string, _ []driver.NamedValue) (driver.Result, error) {
	s.calls = append(s.calls, sql)
	return s.result, s.err
}

func TestCreateTableExecution(t *testing.T) {
	s := &writeSession{}
	db := sql.OpenDB(sessionConnector{Connector: countingConnector{session: s}})
	defer db.Close()
	gate := queryTarget{pool: &profilePool{DB: db}}
	p := config.Profile{Policy: config.Policy{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{DDL: true}}, QueryTimeout: time.Second, MaxBytes: 95}
	revision := 1
	const create = "CREATE TABLE d.items(id BIGINT AUTO_INCREMENT PRIMARY KEY) ENGINE=InnoDB AUTO_INCREMENT=100000000"
	run := func(sql string) error {
		_, err := gate.runQuery(t.Context(), p, executeInput{SQL: sql, Revision: &revision})
		return err
	}
	if err := run(create); err == nil || toolDiagnostic(err).Code != "RESULT_ERROR" {
		t.Fatalf("expected budget rejection before DDL, got %v", err)
	}
	p.MaxBytes = 96
	if err := run(create); err != nil {
		t.Fatal(err)
	}
	if err := run(create + " CONNECTION='private_value'"); err == nil {
		t.Fatal("unsupported option accepted")
	} else if d := toolDiagnostic(err); d.Layer != "SQL" || d.Code != "SQL_UNSUPPORTED" || !strings.Contains(d.Hint, "option #3") || strings.Contains(d.Hint, "private_value") {
		t.Fatal(d)
	}
	if err := run(strings.Replace(create, "d.items", "outside.items", 1)); err == nil || toolDiagnostic(err).Code != "PERMISSION_DENIED" {
		t.Fatal(err)
	}
	// Only session inspection and the original authorized CREATE statement should reach the driver.
	if len(s.calls) != 2 || !strings.HasPrefix(s.calls[0], "SELECT @@SESSION.") || s.calls[1] != create {
		t.Fatalf("unexpected database calls %v", s.calls)
	}
}

func TestMutationResult(t *testing.T) {
	s := &writeSession{}
	db := sql.OpenDB(countingConnector{session: s})
	defer db.Close()
	conn := borrow(t, db)
	defer conn.Close()
	s.result.id = -1
	data, err := executeMutation(t.Context(), conn, "INSERT INTO t VALUES (1)", nil)
	if err != nil || !strings.Contains(data, `"lastInsertId":"18446744073709551615"`) {
		t.Fatal(data, err)
	}
	s.result.idErr = errors.New("unavailable")
	if data, err = executeMutation(t.Context(), conn, "INSERT INTO t VALUES (1)", nil); err != nil || data != `{"affectedRows":"1"}` {
		t.Fatal(data, err)
	}
	for code, unknown := range map[uint16]bool{1062: true, 1205: true, 1064: false, 1142: false} {
		s.err = &mysql.MySQLError{Number: code}
		_, err := executeMutation(t.Context(), conn, "INSERT INTO t VALUES (1),(2)", nil)
		d := toolDiagnostic(err)
		if d.MySQLCode != code || d.OutcomeUnknown != unknown || unknown && !strings.Contains(d.Hint, "Never retry automatically") {
			t.Fatal(code, d)
		}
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
	p := config.Profile{Policy: config.Policy{Database: "d", Databases: []string{"d"}, Allow: config.Permissions{Select: true, Update: true, DDL: true}}, QueryTimeout: time.Second, MaxOpen: 1, MaxRows: 10, MaxBytes: 256}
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
			db := sql.OpenDB(sessionConnector{Connector: c})
			defer db.Close()
			revision := 1
			gate := queryTarget{pool: &profilePool{DB: db}}
			raw, err := gate.runQuery(t.Context(), p, executeInput{SQL: tc.sql, Revision: &revision})
			if c.connects != tc.connections || c.queries != tc.queries || c.writes != tc.writes {
				t.Fatalf("connects=%d queries=%d writes=%d err=%v", c.connects, c.queries, c.writes, err)
			}
			if tc.code == "" {
				if err != nil || !json.Valid([]byte(raw)) || strings.Contains(raw, "partial") {
					t.Fatal(raw, err)
				}
			} else if d := toolDiagnostic(err); d.Code != tc.code || d.RetryCount != tc.connections-1 || d.OutcomeUnknown != (tc.writes > 0) {
				t.Fatalf("unexpected diagnostic %+v", d)
			}
		})
	}
}
