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
	"github.com/ai-acexy/mcp-mysql/internal/route"
	"github.com/go-sql-driver/mysql"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var version = "0.1.1-dev"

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
	db.DB = sql.OpenDB(sessionConnector{Connector: conn})
	db.SetMaxOpenConns(p.MaxOpen)
	db.SetMaxIdleConns(min(2, p.MaxOpen))
	db.SetConnMaxIdleTime(2 * time.Minute)
	db.SetConnMaxLifetime(15 * time.Minute)
	return db, nil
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
