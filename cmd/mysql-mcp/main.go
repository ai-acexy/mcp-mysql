package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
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
	Revision *int     `json:"revision,omitempty" jsonschema:"Use the revision from the same response as the selected profile to reject stale requests."`
	SQL      string   `json:"sql" jsonschema:"One authorized MySQL statement"`
	Params   []string `json:"params,omitempty" jsonschema:"String values for ? placeholders in SQL order"`
}

type result struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated"`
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
	c.User, c.Passwd, c.Net, c.Addr, c.DBName = p.User, password, "tcp", p.Address, p.Database
	c.Timeout = p.ConnectTimeout
	// SSH 转发通道未必支持单独设置读写期限，仍由请求上下文控制总时限。
	if p.SSH == nil {
		c.ReadTimeout = p.QueryTimeout
		c.WriteTimeout = p.QueryTimeout
	}
	c.MultiStatements = false
	c.InterpolateParams = false
	c.DialFunc = dial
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
				return nil, err
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(crt) {
				return nil, errors.New("caFile contains no PEM certificates")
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

// 同一实例内多个别名可能指向同一张表，结构变更期间暂停其他执行。
var schemaLock sync.RWMutex

func runQuery(ctx context.Context, db *sql.DB, p config.Profile, input statement) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, p.QueryTimeout)
	defer cancel()
	if len(input.SQL) == 0 || len(input.SQL) > 64<<10 {
		return nil, errors.New("invalid SQL length")
	}
	if len(input.Params) > 128 {
		return result{}, errors.New("query policy: too many parameters")
	}
	values := make([]any, len(input.Params))
	for i, p := range input.Params {
		if len(p) > 64<<10 {
			return result{}, errors.New("query policy: parameter exceeds 64 KiB")
		}
		values[i] = p
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return result{}, databaseError("connection", err)
	}
	defer conn.Close()
	var mode, dbName, charset, connectionCharset, engine, version string
	if err := conn.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode,DATABASE(),@@character_set_client,@@character_set_connection,@@default_storage_engine,VERSION()").Scan(&mode, &dbName, &charset, &connectionCharset, &engine, &version); err != nil {
		return result{}, databaseError("read SQL mode", err)
	}
	if err := sessionError(dbName == p.Database, charset, connectionCharset, version); err != nil {
		return nil, err
	}
	plan, err := query.Authorize(input.SQL, mode, p, input.Params...)
	if err != nil {
		return result{}, fmt.Errorf("query policy: %w", err)
	}
	if (plan.Write || plan.DDL) && p.MaxBytes < 96 {
		return nil, errors.New("write result budget too small")
	}
	if plan.DDL {
		if !schemaLock.TryLock() {
			return nil, errors.New("schema is busy")
		}
		defer schemaLock.Unlock()
		defer conn.Raw(func(any) error { return driver.ErrBadConn })
		if !strings.EqualFold(engine, "innodb") {
			return nil, errors.New("DDL requires InnoDB")
		}
		if err := verifyObjects(ctx, conn, plan); err != nil {
			return nil, err
		}
		return mutate(ctx, conn, nil, input.SQL, values)
	}
	if !schemaLock.TryRLock() {
		return nil, errors.New("schema change in progress")
	}
	defer schemaLock.RUnlock()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: !plan.Write})
	if err != nil {
		return result{}, databaseError("begin transaction", err)
	}
	defer tx.Rollback()
	if err := verifyObjects(ctx, tx, plan); err != nil {
		return nil, err
	}
	if plan.Write {
		return mutate(ctx, tx, tx, input.SQL, values)
	}
	queryCtx, stop := context.WithCancel(ctx)
	defer stop()
	rows, err := tx.QueryContext(queryCtx, input.SQL, values...)
	if err != nil {
		return result{}, databaseError("query", err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return result{}, databaseError("result metadata", err)
	}
	out := result{Columns: columns, Rows: [][]any{}}
	header, err := json.Marshal(out)
	if err != nil || len(header) > p.MaxBytes {
		return nil, errors.New("column metadata exceeds result budget")
	}
	size := len(header)
	for rows.Next() {
		if len(out.Rows) >= p.MaxRows {
			out.Truncated = true
			stop()
			return out, nil
		}
		data := make([]any, len(columns))
		ptr := make([]any, len(columns))
		for i := range data {
			ptr[i] = &data[i]
		}
		if err := rows.Scan(ptr...); err != nil {
			return result{}, databaseError("scan row", err)
		}
		for i, v := range data {
			switch x := v.(type) {
			case []byte:
				// Keep DECIMAL/date strings exact and render non-UTF-8 bytes losslessly.
				if utf8.Valid(x) {
					data[i] = string(x)
				} else {
					data[i] = map[string]string{"base64": base64.StdEncoding.EncodeToString(x)}
				}
			case int64:
				data[i] = fmt.Sprint(x)
			case uint64:
				data[i] = fmt.Sprint(x)
			}
		}
		b, err := json.Marshal(data)
		if err != nil {
			return result{}, errors.New("encode result row")
		}
		if len(out.Rows) > 0 {
			size++
		}
		size += len(b)
		if size > p.MaxBytes {
			out.Truncated = true
			stop()
			return out, nil
		}
		out.Rows = append(out.Rows, data)
	}
	if err := rows.Err(); err != nil {
		return result{}, databaseError("read result", err)
	}
	return out, nil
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
			return err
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

func execute(ctx context.Context, db *sql.DB, p config.Profile, input statement) (*mcp.CallToolResult, any, error) {
	out, err := runQuery(ctx, db, p, input)
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(out)
	if err != nil || len(data) > p.MaxBytes {
		return nil, nil, errors.New("response exceeds budget")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil, nil
}
