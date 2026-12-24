package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/ai-acexy/mcp-mysql/internal/gen"
	"github.com/ai-acexy/mcp-mysql/internal/route"
	"github.com/go-sql-driver/mysql"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Release builds inject the package version with -ldflags.
var version = "dev"

func newProfilePool(p config.Profile) (*profilePool, error) {
	password := p.Password()
	if password == "" {
		return nil, errors.New("MySQL password environment variable is empty")
	}
	dial, err := route.New(p)
	if err != nil {
		return nil, err
	}
	c := mysql.NewConfig()
	// Use sanitized diagnostics because the driver may log raw addresses when closing an interrupted connection.
	c.Logger = &mysql.NopLogger{}
	c.User, c.Passwd, c.Net, c.Addr, c.DBName = p.User, password, "tcp", p.Address, p.Database
	// SSH channels may lack independent read and write deadlines. The request context still bounds total time.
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
	return openProfilePool(sessionConnector{Connector: conn, connectTimeout: p.ConnectTimeout}, p.MaxOpen), nil
}

// 重连复用当前配置已构建好的连接器，避免重新读取磁盘上的配置、证书或密钥。
func openProfilePool(connector sessionConnector, maxOpen int) *profilePool {
	db := &profilePool{DB: sql.OpenDB(connector), connector: connector}
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(min(2, maxOpen))
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(15 * time.Minute)
	return db
}

func main() {
	if err := start(); err != nil {
		fmt.Fprintln(os.Stderr, "mysql-mcp:", err)
		os.Exit(1)
	}
}

func start() error {
	if len(os.Args) > 1 && os.Args[1] == "gen" {
		return gen.Run(os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	}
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
		db, err := newProfilePool(p)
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
