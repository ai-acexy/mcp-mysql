// Package route opens the configured TCP path without implicit direct fallback.
package route

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/net/proxy"
)

type Dial func(context.Context, string, string) (net.Conn, error)

func New(p config.Profile) (Dial, error) {
	timeout := p.ConnectTimeout
	if timeout == 0 {
		timeout = 8 * time.Second
	}
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	next := Dial(d.DialContext)
	if p.Proxy != nil {
		var password string
		if p.Proxy.PasswordEnv != "" {
			password = p.Proxy.Password()
			if password == "" {
				return nil, failed("PROXY_AUTH_FAILED", errors.New("proxy password environment variable is empty"))
			}
		}
		pr := *p.Proxy
		if pr.Type == "socks5" {
			var auth *proxy.Auth
			if pr.User != "" {
				auth = &proxy.Auth{User: pr.User, Password: password}
			}
			s, err := proxy.SOCKS5("tcp", pr.Address, auth, d)
			if err != nil {
				return nil, failed("PROXY_CONNECTION_FAILED", fmt.Errorf("configure SOCKS5: %w", err))
			}
			ctxDialer, ok := s.(proxy.ContextDialer)
			if !ok {
				return nil, failed("PROXY_CONNECTION_FAILED", errors.New("SOCKS5 dialer must support cancellation"))
			}
			next = ctxDialer.DialContext
		} else {
			next = httpConnect(d, pr, password)
		}
	}
	if p.Proxy != nil {
		next = classifyDial(next, "PROXY")
	} else if p.SSH != nil {
		next = classifyDial(next, "SSH")
	} else {
		next = classifyDial(next, "MYSQL")
	}
	if p.SSH == nil {
		return next, nil
	}
	dial, err := sshDial(next, *p.SSH)
	if err != nil {
		return nil, err
	}
	return classifyDial(dial, "SSH"), nil
}

func httpConnect(d *net.Dialer, p config.Proxy, password string) Dial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := d.DialContext(ctx, "tcp", p.Address)
		if err != nil {
			return nil, fmt.Errorf("dial HTTP proxy: %w", err)
		}
		ok := false
		defer func() {
			if !ok {
				conn.Close()
			}
		}()
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
		if deadline, yes := ctx.Deadline(); yes {
			if err := conn.SetDeadline(deadline); err != nil {
				return nil, err
			}
		}
		var wire net.Conn = conn
		if p.Type == "https-connect" {
			host, _, err := net.SplitHostPort(p.Address)
			if err != nil {
				return nil, err
			}
			t := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
			if err := t.HandshakeContext(ctx); err != nil {
				return nil, failed("PROXY_TLS_FAILED", fmt.Errorf("HTTPS proxy TLS: %w", err))
			}
			wire = t
		}
		req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: address}, Host: address, Header: make(http.Header)}
		if p.User != "" {
			basic := base64.StdEncoding.EncodeToString([]byte(p.User + ":" + password))
			req.Header.Set("Proxy-Authorization", "Basic "+basic)
		}
		if err := req.Write(wire); err != nil {
			return nil, fmt.Errorf("send CONNECT: %w", err)
		}
		limit := &io.LimitedReader{R: wire, N: 32 << 10}
		r := bufio.NewReader(limit)
		resp, err := http.ReadResponse(r, req)
		if err != nil {
			return nil, fmt.Errorf("read CONNECT response: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			code := "PROXY_CONNECT_REJECTED"
			if resp.StatusCode == http.StatusProxyAuthRequired {
				code = "PROXY_AUTH_FAILED"
			}
			return nil, failed(code, fmt.Errorf("CONNECT rejected: HTTP %d", resp.StatusCode))
		}
		// Preserve bytes already buffered (MySQL often sends the greeting immediately).
		// Read the buffered prefix before switching back to the unlimited connection.
		b, err := r.Peek(r.Buffered())
		if err != nil {
			return nil, err
		}
		prefix := append([]byte(nil), b...)
		if err := conn.SetDeadline(time.Time{}); err != nil {
			return nil, err
		}
		if !stop() {
			return nil, ctx.Err()
		}
		ok = true
		return &prefixedConn{Conn: wire, reader: io.MultiReader(bytes.NewReader(prefix), wire)}, nil
	}
}

type prefixedConn struct {
	net.Conn
	reader io.Reader
}

func (c *prefixedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

type ownedSSHConn struct {
	net.Conn
	raw    net.Conn
	client *ssh.Client
	once   sync.Once
}

func (c *ownedSSHConn) Close() error {
	var err error
	c.once.Do(func() { c.raw.SetDeadline(time.Now()); err = c.client.Close() })
	return err
}

func sshDial(upstream Dial, s config.SSH) (Dial, error) {
	// Skip host verification only when no file is configured. Fail on load or verification errors.
	var checkHost ssh.HostKeyCallback
	if s.KnownHosts == "" {
		checkHost = ssh.InsecureIgnoreHostKey()
	} else {
		var err error
		checkHost, err = knownhosts.New(s.KnownHosts)
		if err != nil {
			return nil, failed("SSH_HOST_KEY_FAILED", fmt.Errorf("load SSH known_hosts: %w", err))
		}
	}
	verify := checkHost
	checkHost = func(host string, remote net.Addr, key ssh.PublicKey) error {
		if err := verify(host, remote, key); err != nil {
			return failed("SSH_HOST_KEY_FAILED", err)
		}
		return nil
	}
	var signer ssh.Signer
	var agentPath string
	if s.Agent {
		agentPath = os.Getenv("SSH_AUTH_SOCK")
		if agentPath == "" {
			return nil, failed("SSH_AGENT_FAILED", errors.New("SSH agent requested but SSH_AUTH_SOCK is empty"))
		}
	} else {
		key, err := os.ReadFile(s.KeyFile)
		if err != nil {
			return nil, failed("SSH_KEY_INVALID", fmt.Errorf("read SSH key: %w", err))
		}
		if s.KeyPassphraseEnv != "" {
			passphrase := s.Passphrase()
			if passphrase == "" {
				return nil, failed("SSH_KEY_INVALID", errors.New("SSH key passphrase environment variable is empty"))
			}
			signer, err = ssh.ParsePrivateKeyWithPassphrase(key, []byte(passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey(key)
		}
		if err != nil {
			return nil, failed("SSH_KEY_INVALID", fmt.Errorf("parse SSH key: %w", err))
		}
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		cfg := &ssh.ClientConfig{User: s.User, HostKeyCallback: checkHost}
		if signer != nil {
			cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
		}
		if agentPath != "" {
			agentConn, err := (&net.Dialer{}).DialContext(ctx, "unix", agentPath)
			if err != nil {
				return nil, failed("SSH_AGENT_FAILED", fmt.Errorf("connect SSH agent: %w", err))
			}
			defer agentConn.Close()
			if deadline, ok := ctx.Deadline(); ok {
				if err := agentConn.SetDeadline(deadline); err != nil {
					return nil, err
				}
			}
			stop := context.AfterFunc(ctx, func() { agentConn.Close() })
			defer stop()
			cfg.Auth = []ssh.AuthMethod{ssh.PublicKeysCallback(agent.NewClient(agentConn).Signers)}
		}
		raw, err := upstream(ctx, "tcp", s.Address)
		if err != nil {
			return nil, fmt.Errorf("reach SSH jump host: %w", err)
		}
		ok := false
		defer func() {
			if !ok {
				raw.Close()
			}
		}()
		stop := context.AfterFunc(ctx, func() { raw.Close() })
		defer stop()
		if deadline, yes := ctx.Deadline(); yes {
			if err := raw.SetDeadline(deadline); err != nil {
				return nil, err
			}
		}
		c, channels, requests, err := ssh.NewClientConn(raw, s.Address, cfg)
		if err != nil {
			code := "SSH_HANDSHAKE_FAILED"
			if strings.HasPrefix(err.Error(), "ssh: handshake failed: ssh: unable to authenticate,") {
				code = "SSH_AUTH_FAILED"
			}
			return nil, failed(code, fmt.Errorf("SSH handshake: %w", err))
		}
		client := ssh.NewClient(c, channels, requests)
		channel, err := client.DialContext(ctx, "tcp", address)
		if err != nil {
			client.Close()
			return nil, failed("SSH_FORWARD_FAILED", fmt.Errorf("open SSH forwarding channel: %w", err))
		}
		if err := raw.SetDeadline(time.Time{}); err != nil {
			client.Close()
			return nil, err
		}
		if !stop() {
			client.Close()
			return nil, ctx.Err()
		}
		ok = true
		return &ownedSSHConn{Conn: channel, client: client, raw: raw}, nil
	}, nil
}
