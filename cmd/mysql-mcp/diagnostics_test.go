package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"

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
		{&mysql.MySQLError{Number: 1045, SQLState: [5]byte{'2', '8', '0', '0', '0'}, Message: "private"}, "1045 SQLSTATE 28000: authentication denied"},
		{&mysql.MySQLError{Number: 3159, Message: "private"}, "secure transport"},
		{errors.New("private"), "handshake"},
	} {
		got := databaseError("connection", fmt.Errorf("private: %w", tc.err)).Error()
		if !strings.HasPrefix(got, "connection: ") || !strings.Contains(got, tc.want) || strings.Contains(got, "private") || strings.ContainsRune(got, 0) {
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
