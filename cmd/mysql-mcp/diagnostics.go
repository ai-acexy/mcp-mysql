package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/ai-acexy/mcp-mysql/internal/query"
	"github.com/ai-acexy/mcp-mysql/internal/route"
	"github.com/go-sql-driver/mysql"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func sessionError(databaseMatches bool, charset, connectionCharset, version string) error {
	switch {
	case !databaseMatches:
		return problem("MYSQL", "MYSQL_SESSION_INVALID", "Unsupported MySQL session.", "check the exact default database name and case")
	case charset != "utf8mb4" || connectionCharset != "utf8mb4":
		return problem("MYSQL", "MYSQL_SESSION_INVALID", "Unsupported MySQL session.", "client and connection character sets must both be utf8mb4")
	case !strings.HasPrefix(version, "8.") || strings.Contains(strings.ToLower(version), "mariadb"):
		return problem("MYSQL", "MYSQL_SESSION_INVALID", "Unsupported MySQL session.", "requires MySQL 8.x, excluding MariaDB")
	}
	return nil
}

var mysqlProblems = map[uint16]struct{ layer, code, hint string }{
	1040: {"MYSQL", "MYSQL_CONNECTION_LIMIT", "server connection limit reached"},
	1205: {"SQL", "LOCK_TIMEOUT", "check lock waits and transaction duration"},
	1213: {"SQL", "DEADLOCK", "a deadlock occurred, verify the transaction outcome"},
	3024: {"SQL", "QUERY_TIMEOUT", "check query execution time and server limits"},
	1044: {"MYSQL", "MYSQL_PERMISSION_DENIED", "check account grants for the configured database"},
	1045: {"MYSQL", "MYSQL_AUTH_FAILED", "authentication denied; check credentials, allowed client hosts and account TLS requirements"},
	1049: {"MYSQL", "MYSQL_DATABASE_NOT_FOUND", "check the configured database name and case"},
	1054: {"MYSQL", "MYSQL_ERROR", "check column names and aliases against the authorized schema"},
	1062: {"MYSQL", "MYSQL_ERROR", "duplicate key; check unique constraints before changing data"},
	1064: {"SQL", "SQL_SYNTAX_ERROR", "check MySQL syntax and placeholder positions"},
	1142: {"MYSQL", "MYSQL_PERMISSION_DENIED", "MySQL denied this operation. Do not retry it. Check account grants. For read tasks, list permitted views with SHOW FULL TABLES WHERE Table_type = 'VIEW' in the intended default database. Check profile permissions before reading a view"},
	1143: {"MYSQL", "MYSQL_PERMISSION_DENIED", "check column privileges"},
	1227: {"MYSQL", "MYSQL_PERMISSION_DENIED", "insufficient account privileges"},
	1146: {"MYSQL", "MYSQL_ERROR", "check table names and case in the authorized schema"},
	3159: {"MYSQL", "MYSQL_TLS_FAILED", "server requires secure transport; enable verified MySQL TLS"},
}

// Cache and expose only sanitized fields. Keep driver errors, proxy responses, addresses and file paths private.
type diagnostic struct {
	Layer          string         `json:"layer"`
	Code           string         `json:"code"`
	Message        string         `json:"message"`
	Hint           string         `json:"hint"`
	MySQLCode      uint16         `json:"mysqlCode,omitempty"`
	SQLState       string         `json:"sqlState,omitempty"`
	Issues         []config.Issue `json:"issues,omitempty"`
	Truncated      bool           `json:"truncated,omitempty"`
	connectFailed  bool
	RetryCount     int  `json:"retryCount,omitempty"`
	OutcomeUnknown bool `json:"outcomeUnknown,omitempty"`
}

func (d *diagnostic) Error() string { return d.Code + ": " + d.Message + " " + d.Hint }

func problem(layer, code, message, hint string) *diagnostic {
	return &diagnostic{Layer: layer, Code: code, Message: message, Hint: hint}
}

var routeHints = map[string]struct{ message, hint string }{
	"PROXY_AUTH_FAILED":       {"Proxy authentication failed.", "Check the proxy credentials and accepted authentication methods."},
	"PROXY_CONNECTION_FAILED": {"Could not establish the proxy connection.", "Check the proxy listener, protocol and access to the next hop."},
	"PROXY_TIMEOUT":           {"Proxy connection timed out.", "Check proxy reachability and the connection timeout."},
	"PROXY_TLS_FAILED":        {"HTTPS proxy TLS handshake failed.", "Verify the HTTPS proxy certificate, hostname and trust chain."},
	"PROXY_CONNECT_REJECTED":  {"The proxy rejected CONNECT.", "Check the proxy CONNECT policy and destination."},
	"SSH_CONNECTION_FAILED":   {"Could not reach the SSH jump host.", "Check jump host reachability and the SSH listener."},
	"SSH_AGENT_FAILED":        {"SSH agent unavailable.", "Check the SSH agent and SSH_AUTH_SOCK."},
	"SSH_AUTH_FAILED":         {"SSH authentication failed.", "Check the SSH username, authorized keys and authentication methods."},
	"SSH_KEY_INVALID":         {"Cannot load the SSH private key.", "Check the SSH private key file, format and passphrase."},
	"SSH_HOST_KEY_FAILED":     {"SSH host key verification failed.", "Verify the jump host identity and the configured knownHosts file."},
	"SSH_HANDSHAKE_FAILED":    {"SSH handshake failed.", "Check SSH protocol compatibility and jump host logs."},
	"SSH_FORWARD_FAILED":      {"Could not open the SSH forwarding channel.", "Check SSH forwarding permissions and MySQL reachability from the jump host."},
	"MYSQL_CONNECTION_FAILED": {"Could not connect to MySQL.", "Check the MySQL address, port and listener."},
}

func routeProblem(f *route.Failure) *diagnostic {
	layer, _, _ := strings.Cut(f.Code, "_")
	info, ok := routeHints[f.Code]
	if !ok {
		return problem("TRANSPORT", "CONNECTION_FAILED", "Connection failed.", "Check the configured route.")
	}
	message := info.message
	var timeout net.Error
	if errors.Is(f, syscall.ECONNREFUSED) {
		message += " Connection refused."
	} else if errors.Is(f, context.DeadlineExceeded) || errors.As(f, &timeout) && timeout.Timeout() {
		message += " Connection deadline exceeded."
	}
	return problem(layer, f.Code, message, info.hint)
}

func poolError(err error) *diagnostic {
	var f *route.Failure
	var d *diagnostic
	switch {
	case errors.As(err, &f):
		d = routeProblem(f)
	case errors.Is(err, errCA):
		d = problem("MYSQL", "MYSQL_TLS_FAILED", "MySQL TLS setup failed.", "Check the TLS CA file and PEM format.")
	default:
		d = problem("POOL", "PROFILE_UNAVAILABLE", "Cannot initialize the connection pool.", "Check credentials and route settings.")
	}
	d.Hint += " Reload YAML or restart after fixing the configuration."
	return d
}

func mysqlProblem(e *mysql.MySQLError) *diagnostic {
	info, ok := mysqlProblems[e.Number]
	if !ok {
		info.layer, info.code, info.hint = "MYSQL", "MYSQL_ERROR", "Check the MySQL error number and server logs"
	}
	d := problem(info.layer, info.code, fmt.Sprintf("MySQL error %d.", e.Number), info.hint+".")
	d.MySQLCode = e.Number
	if state := string(e.SQLState[:]); strings.Trim(state, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == "" {
		d.SQLState = state
	}
	return d
}

func (d *diagnostic) transientConnection() bool {
	switch d.Code {
	case "CONNECTION_LOST", "CONNECTION_FAILED", "CONNECTION_TIMEOUT", "MYSQL_CONNECTION_FAILED",
		"PROXY_CONNECTION_FAILED", "PROXY_TIMEOUT", "SSH_CONNECTION_FAILED", "SSH_FORWARD_FAILED":
		return true
	}
	return false
}

func connectionFailure(err error) bool {
	var d *diagnostic
	if !errors.As(err, &d) {
		return errors.Is(err, driver.ErrBadConn)
	}
	switch d.Layer {
	case "TRANSPORT", "SSH", "PROXY":
		return true
	case "MYSQL":
		switch d.Code {
		case "MYSQL_CONNECTION_FAILED", "MYSQL_AUTH_FAILED", "MYSQL_TLS_FAILED", "MYSQL_DATABASE_NOT_FOUND":
			return true
		}
	}
	return d.connectFailed
}

func databaseError(stage string, err error) (d *diagnostic) {
	defer func() {
		d.connectFailed = (stage == "connection" || stage == "ping" || stage == "initialize session" || stage == "enable autocommit") && d.Code != "CANCELLED"
	}()
	var f *route.Failure
	var dbErr *mysql.MySQLError
	var cert *tls.CertificateVerificationError
	var hostname x509.HostnameError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var network net.Error
	var dns *net.DNSError
	switch {
	case errors.Is(err, context.Canceled):
		return problem("REQUEST", "CANCELLED", "Request cancelled.", "Check whether the caller cancelled the operation.")
	case errors.As(err, &f):
		return routeProblem(f)
	case errors.As(err, &dbErr):
		return mysqlProblem(dbErr)
	case errors.Is(err, mysql.ErrNoTLS):
		return problem("MYSQL", "MYSQL_TLS_FAILED", "Server does not advertise TLS.", "Check MySQL TLS support.")
	case errors.As(err, &hostname):
		return problem("MYSQL", "MYSQL_TLS_FAILED", "MySQL certificate name mismatch.", "Verify the configured TLS server name.")
	case errors.As(err, &authority):
		return problem("MYSQL", "MYSQL_TLS_FAILED", "MySQL certificate authority is not trusted.", "Check the configured CA trust chain.")
	case errors.As(err, &cert), errors.As(err, &invalid):
		return problem("MYSQL", "MYSQL_TLS_FAILED", "MySQL TLS certificate verification failed.", "Check the MySQL certificate and CA trust chain.")
	case errors.Is(err, mysql.ErrUnknownPlugin), errors.Is(err, mysql.ErrCleartextPassword):
		return problem("MYSQL", "MYSQL_AUTH_FAILED", "Unsupported authentication method.", "Check the MySQL account authentication plugin.")
	case errors.As(err, &dns):
		return problem("TRANSPORT", "DNS_FAILED", "DNS lookup failed.", "Check the configured host and resolver.")
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout():
		if stage == "ping" || stage == "connection" {
			return problem("TRANSPORT", "CONNECTION_TIMEOUT", "Connection deadline exceeded.", "Check route reachability and connection timeout.")
		}
		return problem("SQL", "QUERY_TIMEOUT", "Query deadline exceeded.", "Check query cost, lock waits and query timeout.")
	case errors.Is(err, syscall.ECONNREFUSED):
		return problem("TRANSPORT", "CONNECTION_FAILED", "TCP connection refused.", "Check the configured route and listener.")
	case errors.Is(err, driver.ErrBadConn), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, mysql.ErrInvalidConn), errors.As(err, &network):
		return problem("TRANSPORT", "CONNECTION_LOST", "Database connection interrupted.", "Check the configured proxy, SSH tunnel and MySQL availability.")
	}
	if stage == "ping" || stage == "connection" {
		return problem("TRANSPORT", "CONNECTION_FAILED", "Connection failed.", "Check the configured route, handshake and authentication settings.")
	}
	return problem("MYSQL", "MYSQL_ERROR", "Database operation failed.", "Check server logs for the failing operation.")
}

var errCA = errors.New("invalid MySQL TLS CA")

func resultError(message string) *diagnostic {
	return problem("SQL", "RESULT_ERROR", message, "Select fewer columns or check the response budget.")
}
func toolDiagnostic(err error) *diagnostic {
	var d *diagnostic
	if errors.As(err, &d) {
		return d
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return problem("REQUEST", "REQUEST_INTERRUPTED", "Request cancelled or timed out.", "Check the current revision before continuing.")
	}
	var rejection *query.Rejection
	if errors.As(err, &rejection) {
		layer := "SQL"
		switch rejection.Code {
		case "PERMISSION_DENIED", "METADATA_SCOPE_REQUIRED":
			layer = "POLICY"
		case "REVISION_REQUIRED":
			layer = "CONFIG"
		}
		return problem(layer, rejection.Code, "Statement rejected.", rejection.Hint)
	}
	return problem("REQUEST", "OPERATION_FAILED", "Operation failed.", "Check the request and server logs.")
}

func toolFailure(err error) *mcp.CallToolResult {
	d := toolDiagnostic(err)
	data, _ := json.Marshal(d)
	return &mcp.CallToolResult{IsError: true, StructuredContent: d, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}
}
