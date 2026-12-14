package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/ai-acexy/mcp-mysql/internal/query"
	"github.com/ai-acexy/mcp-mysql/internal/route"
	"github.com/go-sql-driver/mysql"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var version = "0.1.1-dev"

type statement struct {
	Profile  string   `json:"profile" jsonschema:"Exact profiles[].name of the requested available environment. Never substitute a database name or another profile."`
	Revision *int     `json:"revision,omitempty" jsonschema:"Required for writes and DDL. Use the revision from the latest list or reload."`
	SQL      string   `json:"sql" jsonschema:"One authorized MySQL statement"`
	Params   []string `json:"params,omitempty" jsonschema:"Optional string values for unquoted ? placeholders in SQL order. Omit for static SQL."`
}

func pool(p config.Profile) (*profilePool, error) {
	password := p.Password()
	if password == "" {
		return nil, errors.New("MySQL password environment variable is empty")
	}
	dial, err := route.New(p)
	if err != nil {
		return nil, err
	}
	c := mysql.NewConfig()
	// 驱动关闭已中断的传输时可能写出原始地址，仅使用本服务的脱敏诊断。
	c.Logger = &mysql.NopLogger{}
	c.User, c.Passwd, c.Net, c.Addr, c.DBName = p.User, password, "tcp", p.Address, p.Database
	c.Timeout = p.ConnectTimeout
	// SSH 转发通道未必支持单独设置读写期限，仍由请求上下文控制总时限。
	if p.SSH == nil {
		c.ReadTimeout = p.QueryTimeout
		c.WriteTimeout = p.QueryTimeout
	}
	c.MultiStatements = false
	c.InterpolateParams = false
	c.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		wire, err := dial(ctx, network, address)
		if handle, ok := ctx.Value(wireKey{}).(*wireHandle); ok && err == nil {
			handle.conn = wire
		}
		return wire, err
	}
	c.Collation = "utf8mb4_unicode_ci"
	if p.TLSEnabled {
		name := p.TLSServerName
		if name == "" {
			name, _, _ = net.SplitHostPort(p.Address)
		}
		c.TLS = &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12}
		if p.CAFile != "" {
			crt, err := os.ReadFile(p.CAFile)
			if err != nil {
				return nil, errCA
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(crt) {
				return nil, errCA
			}
			c.TLS.RootCAs = roots
		}
	}
	conn, err := mysql.NewConnector(c)
	if err != nil {
		return nil, err
	}
	db := &profilePool{}
	db.DB = sql.OpenDB(keepAliveConnector{Connector: conn, health: &db.health})
	db.SetMaxOpenConns(p.MaxOpen)
	db.SetMaxIdleConns(min(2, p.MaxOpen))
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(15 * time.Minute)
	return db, nil
}

// 在 Scan 回调内消费驱动缓冲区，避免 database/sql 先复制整个大字段。
// 字节切片只在本次回调期间有效，不保留给下一行。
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

func runQuery(ctx context.Context, db *sql.DB, p config.Profile, input statement) ([]byte, error) {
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
	result, err := runQueryOnce(ctx, db, p, input, values, false)
	var d *diagnostic
	if err == nil || ctx.Err() != nil || !errors.As(err, &d) || d.OutcomeUnknown || !d.transientConnection() {
		return result, err
	}
	// 建连阶段还没有会话模式，只在默认模式可确认是授权查询时重试。
	// 新连接仍按实际模式重新授权，且重试路径绝不允许执行写入。
	if d.connectFailed {
		plan, checkErr := query.Authorize(input.SQL, "", p, input.Params...)
		if checkErr != nil || plan.Write || plan.DDL || ctx.Err() != nil {
			return nil, err
		}
	}
	result, err = runQueryOnce(ctx, db, p, input, values, true)
	if err != nil {
		// 池忙等诊断可能是共享对象，不能原地修改。
		failure := *toolDiagnostic(err)
		failure.RetryCount = 1
		return nil, &failure
	}
	return result, nil
}

func runQueryOnce(ctx context.Context, db *sql.DB, p config.Profile, input statement, values []any, retry bool) ([]byte, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			st := db.Stats()
			if st.MaxOpenConnections > 0 && st.InUse >= st.MaxOpenConnections {
				return nil, poolBusy
			}
		}
		return nil, databaseError("connection", err)
	}
	defer conn.Close()
	var wire *wireHandle
	if err := conn.Raw(func(c any) error { wire = c.(*keepAliveConn).wire; return nil }); err != nil {
		return nil, err
	}
	// 包括驱动关闭 Rows、排空结果及 SSH 通道时的取消。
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
	queryCtx, stop := context.WithCancel(ctx)
	defer stop()
	rows, err := conn.QueryContext(queryCtx, input.SQL, values...)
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

func main() {
	if err := start(); err != nil {
		fmt.Fprintln(os.Stderr, "mysql-mcp:", err)
		os.Exit(1)
	}
}

func start() error {
	showVersion := flag.Bool("version", false, "print version without reading configuration")
	check := flag.String("check", "", "test one named profile, with an authenticated ping")
	flag.Parse()
	if *showVersion {
		fmt.Println("mysql-mcp", version)
		return nil
	}
	spec, err := config.Read()
	if err != nil {
		return err
	}
	if *check != "" {
		p, ok := spec.Profiles[*check]
		if !ok {
			return errors.New("unknown profile")
		}
		db, err := pool(p)
		if err != nil {
			return poolError(err)
		}
		defer db.Close()
		ctx, stop := context.WithTimeout(context.Background(), 12*time.Second)
		defer stop()
		if err := db.PingContext(ctx); err != nil {
			return databaseError("ping", err)
		}
		fmt.Fprintln(os.Stderr, "profile connection OK:", *check)
		return nil
	}
	rt := newRuntime(spec)
	defer rt.close()
	s := newServer(rt)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if spec.HTTP != nil {
		return serveHTTP(ctx, s, spec.HTTP)
	}
	return s.Run(ctx, &mcp.StdioTransport{})
}

func execute(ctx context.Context, db *profilePool, p config.Profile, input statement) (*mcp.CallToolResult, any, error) {
	data, err := runQuery(ctx, db.DB, p, input)
	if err == nil {
		db.health.record(nil)
	} else if connectionFailure(err) {
		db.health.invalidate()
	}
	if err != nil {
		return nil, nil, err
	}
	if len(data) > p.MaxBytes {
		return nil, nil, resultError("Response exceeds budget.")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil, nil
}
