package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/ai-acexy/mcp-mysql/internal/route"
	"github.com/go-sql-driver/mysql"
)

func TestDatabaseError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "deadline exceeded"},
		{syscall.ECONNREFUSED, "connection refused"},
		{&net.DNSError{Name: "private"}, "DNS"},
		{mysql.ErrNoTLS, "does not advertise TLS"},
		{x509.HostnameError{Host: "private"}, "name mismatch"},
		{x509.UnknownAuthorityError{}, "not trusted"},
		{&mysql.MySQLError{Number: 1045, SQLState: [5]byte{'2', '8', '0', '0', '0'}, Message: "private"}, "authentication denied"},
		{&mysql.MySQLError{Number: 3159, Message: "private"}, "secure transport"},
		{errors.New("private"), "handshake"},
	} {
		got := databaseError("connection", fmt.Errorf("private: %w", tc.err)).Error()
		if !strings.Contains(got, tc.want) || strings.Contains(got, "private") || strings.ContainsRune(got, 0) {
			t.Error(got)
		}
	}
}
func TestSessionError(t *testing.T) {
	if sessionError(true, "utf8mb4", "utf8mb4", "8.4.0") != nil {
		t.Fatal("valid session rejected")
	}
	for _, tc := range []struct {
		match                  bool
		charset, version, want string
	}{
		{false, "utf8mb4", "8.0", "database"}, {true, "utf8", "8.0", "utf8mb4"}, {true, "utf8mb4", "8.0-MariaDB", "MySQL 8.x"}, {true, "utf8mb4", "5.7", "MySQL 8.x"},
	} {
		if err := sessionError(tc.match, "utf8mb4", tc.charset, tc.version); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Error(err)
		}
	}
}

func TestDiagnosticLayers(t *testing.T) {
	for _, tc := range []struct {
		err         error
		layer, code string
	}{
		{&route.Failure{Code: "PROXY_TLS_FAILED", Err: x509.UnknownAuthorityError{}}, "PROXY", "PROXY_TLS_FAILED"},
		{&route.Failure{Code: "SSH_FORWARD_FAILED", Err: io.EOF}, "SSH", "SSH_FORWARD_FAILED"},
		{&mysql.MySQLError{Number: 1142, Message: "sensitive"}, "MYSQL", "MYSQL_PERMISSION_DENIED"},
		{&mysql.MySQLError{Number: 1049}, "MYSQL", "MYSQL_DATABASE_NOT_FOUND"},
		{&mysql.MySQLError{Number: 1064}, "SQL", "SQL_SYNTAX_ERROR"},
		{context.DeadlineExceeded, "SQL", "QUERY_TIMEOUT"},
		{io.EOF, "TRANSPORT", "CONNECTION_LOST"},
	} {
		d := databaseError("query", fmt.Errorf("sensitive: %w", tc.err))
		data, err := json.Marshal(d)
		if err != nil || d.Layer != tc.layer || d.Code != tc.code || d.Message == "" || d.Hint == "" || strings.Contains(string(data), "sensitive") {
			t.Fatal(string(data), err)
		}
	}
	auth := &mysql.MySQLError{Number: 1045, Message: "sensitive", SQLState: [5]byte{'2', '8', '0', '0', '0'}}
	d := databaseError("ping", auth)
	if d.Code != "MYSQL_AUTH_FAILED" || d.MySQLCode != 1045 || d.SQLState != "28000" {
		t.Fatal(d)
	}
	auth.SQLState[0] = 0
	if databaseError("ping", auth).SQLState != "" {
		t.Fatal("invalid state disclosed")
	}
}

func TestFailureStage(t *testing.T) {
	for _, n := range []uint16{1040, 1044, 1142} {
		e := &mysql.MySQLError{Number: n}
		if !connectionFailure(databaseError("connection", e)) || connectionFailure(databaseError("query", e)) {
			t.Fatalf("stage lost for %d", n)
		}
	}
}
