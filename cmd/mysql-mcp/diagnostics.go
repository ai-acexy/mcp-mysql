package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/go-sql-driver/mysql"
)

// 初始化错误可能含文件路径和底层凭据，仅保留可操作的固定诊断。
func poolError(p config.Profile, err error) error {
	hint := "check credentials and route settings"
	switch {
	case strings.HasPrefix(err.Error(), "load SSH known_hosts:"):
		hint = "check the SSH knownHosts file and its format"
	case strings.HasPrefix(err.Error(), "read SSH key:"), strings.HasPrefix(err.Error(), "parse SSH key:"), strings.HasPrefix(err.Error(), "SSH key passphrase"):
		hint = "check the SSH private key and passphrase"
	case strings.HasPrefix(err.Error(), "SSH agent requested"):
		hint = "check SSH_AUTH_SOCK and the SSH agent"
	case p.CAFile != "" && (strings.HasPrefix(err.Error(), "caFile") || strings.HasPrefix(err.Error(), "open ") || strings.HasPrefix(err.Error(), "read ")):
		hint = "check the MySQL TLS CA file and PEM format"
	}
	return fmt.Errorf("PROFILE_UNAVAILABLE: %s, then reload YAML or restart the server.", hint)
}

func sessionError(databaseMatches bool, charset, connectionCharset, version string) error {
	switch {
	case !databaseMatches:
		return errors.New("unsupported MySQL session: check the exact default database name and case")
	case charset != "utf8mb4" || connectionCharset != "utf8mb4":
		return errors.New("unsupported MySQL session: client and connection character sets must both be utf8mb4")
	case !strings.HasPrefix(version, "8.") || strings.Contains(strings.ToLower(version), "mariadb"):
		return errors.New("unsupported MySQL session: requires MySQL 8.x, excluding MariaDB")
	}
	return nil
}

var mysqlHints = map[uint16]string{
	1040: "server connection limit reached",
	1044: "PERMISSION_DENIED: check account grants for the configured database",
	1045: "authentication denied; check credentials, allowed client hosts and account TLS requirements",
	1049: "check the configured database name and case",
	1054: "check column names and aliases against the authorized schema",
	1062: "duplicate key; check unique constraints before changing data",
	1064: "check MySQL syntax and placeholder positions",
	1142: "PERMISSION_DENIED: check account privileges for this operation",
	1143: "PERMISSION_DENIED: check column privileges",
	1227: "PERMISSION_DENIED: insufficient account privileges",
	1146: "check table names and case in the authorized schema",
	3159: "server requires secure transport; enable verified MySQL TLS",
}

// 驱动、代理和证书错误可能包含敏感信息，只返回固定提示和经校验的协议字段。
func databaseError(stage string, err error) error {
	var dbErr *mysql.MySQLError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var hostname x509.HostnameError
	var authority x509.UnknownAuthorityError
	var network net.Error
	var hint string
	switch {
	case errors.Is(err, context.Canceled):
		hint = "cancelled"
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout():
		hint = "deadline exceeded; check route reachability and connection timeout"
		if stage != "connection" && stage != "ping" {
			hint = "deadline exceeded; check query cost, locks and query timeout"
		}
	case errors.As(err, &dbErr):
		hint = fmt.Sprintf("MySQL error %d", dbErr.Number)
		state := string(dbErr.SQLState[:])
		if strings.Trim(state, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == "" {
			hint += " SQLSTATE " + state
		}
		if detail := mysqlHints[dbErr.Number]; detail != "" {
			hint += ": " + detail
		}
	case errors.As(err, &dns):
		hint = "DNS lookup failed; verify the configured host and resolver"
	case errors.Is(err, syscall.ECONNREFUSED):
		hint = "connection refused; check the host, port and listener"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		hint = "network unreachable; check routing and firewall rules"
	case errors.Is(err, mysql.ErrNoTLS):
		hint = "server does not advertise TLS; check the MySQL endpoint and server TLS support"
	case errors.As(err, &hostname):
		hint = "TLS certificate name mismatch; verify the expected name for the database or HTTPS proxy"
	case errors.As(err, &authority):
		hint = "TLS certificate authority not trusted; check the CA chain for the database or HTTPS proxy"
	case errors.As(err, &cert):
		hint = "TLS certificate verification failed; check certificate validity and trust"
	case errors.Is(err, mysql.ErrUnknownPlugin), errors.Is(err, mysql.ErrCleartextPassword):
		hint = "unsupported authentication method; check the account authentication plugin"
	case errors.Is(err, io.EOF), errors.Is(err, mysql.ErrInvalidConn), errors.Is(err, syscall.ECONNRESET):
		hint = "connection closed unexpectedly; check the route and server logs"
	default:
		hint = "database operation failed; check server logs for this stage"
		if stage == "connection" || stage == "ping" {
			hint = "connection failed; check the configured route, handshake and authentication settings"
		}
	}
	return fmt.Errorf("%s: %s", stage, hint)
}
