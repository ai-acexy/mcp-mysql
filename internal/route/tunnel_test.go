package route

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-acexy/mcp-mysql/internal/config"
	"github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Each test service handles one connection and forwards only to the specified loopback endpoint.
func listenOnce(t *testing.T, network, addr string, serve func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(8 * time.Second))
		serve(c)
	}()
	t.Cleanup(func() {
		ln.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("test connection did not close")
		}
	})
	return ln.Addr().String()
}

func relay(client io.ReadWriteCloser, upstream net.Conn) {
	defer upstream.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		io.Copy(upstream, client)
		upstream.Close()
	}()
	io.Copy(client, upstream)
	client.Close()
	<-done
}

func socksConnect(c net.Conn, target, user, secret string) bool {
	read := func(n int) []byte {
		b := make([]byte, n)
		if _, err := io.ReadFull(c, b); err != nil {
			return nil
		}
		return b
	}
	greeting := read(2)
	if len(greeting) != 2 || greeting[0] != 5 {
		return false
	}
	methods := read(int(greeting[1]))
	method := byte(0)
	if user != "" {
		method = 2
	}
	if !bytes.Contains(methods, []byte{method}) {
		return false
	}
	c.Write([]byte{5, method})
	if method == 2 {
		head := read(2)
		if len(head) != 2 || head[0] != 1 || string(read(int(head[1]))) != user {
			return false
		}
		n := read(1)
		if len(n) == 0 || string(read(int(n[0]))) != secret {
			c.Write([]byte{1, 1})
			return false
		}
		c.Write([]byte{1, 0})
	}
	req := read(10)
	if len(req) != 10 || !bytes.Equal(req[:4], []byte{5, 1, 0, 1}) {
		return false
	}
	return net.JoinHostPort(net.IP(req[4:8]).String(), strconv.Itoa(int(binary.BigEndian.Uint16(req[8:])))) == target
}

func testProxy(t *testing.T, kind, target string, cert tls.Certificate, hits *atomic.Int32, auth bool) *config.Proxy {
	p := &config.Proxy{Type: kind}
	var secret string
	if auth {
		p.User, p.PasswordEnv = "test", "TEST_TUNNEL_PASSWORD"
		secret = rand.Text()
		t.Setenv(p.PasswordEnv, secret)
	}
	p.Address = listenOnce(t, "tcp", "127.0.0.1:0", func(c net.Conn) {
		if kind == "socks5" {
			if !socksConnect(c, target, p.User, secret) {
				return
			}
		} else {
			if kind == "https-connect" {
				c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
			}
			req, err := http.ReadRequest(bufio.NewReader(c))
			if err != nil || req.Method != "CONNECT" || req.Host != target {
				return
			}
			if auth && req.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(p.User+":"+secret)) {
				io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
				return
			}
		}
		up, err := net.DialTimeout("tcp", target, time.Second)
		if err != nil {
			return
		}
		hits.Add(1)
		if kind == "socks5" {
			c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
		} else {
			io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		}
		relay(c, up)
	})
	return p
}

func testSigner(t *testing.T) (ed25519.PrivateKey, ssh.Signer) {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return k, s
}

func testJump(t *testing.T, target, mode string, hits *atomic.Int32) *config.SSH {
	t.Helper()
	_, host := testSigner(t)
	key, client := testSigner(t)
	server := &ssh.ServerConfig{PublicKeyCallback: func(meta ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if meta.User() != "test" || !bytes.Equal(k.Marshal(), client.PublicKey().Marshal()) {
			return nil, errors.New("unknown test key")
		}
		return nil, nil
	}}
	server.AddHostKey(host)
	addr := listenOnce(t, "tcp", "127.0.0.1:0", func(c net.Conn) {
		conn, chans, reqs, err := ssh.NewServerConn(c, server)
		if err != nil {
			return
		}
		defer conn.Close()
		go ssh.DiscardRequests(reqs)
		ch, ok := <-chans
		if !ok || ch.ChannelType() != "direct-tcpip" {
			return
		}
		var dst struct {
			Host       string
			Port       uint32
			Origin     string
			OriginPort uint32
		}
		if ssh.Unmarshal(ch.ExtraData(), &dst) != nil || net.JoinHostPort(dst.Host, strconv.Itoa(int(dst.Port))) != target {
			ch.Reject(ssh.Prohibited, "unexpected target")
			return
		}
		up, err := net.DialTimeout("tcp", target, time.Second)
		if err != nil {
			ch.Reject(ssh.ConnectionFailed, "target failed")
			return
		}
		stream, reqs, err := ch.Accept()
		if err != nil {
			up.Close()
			return
		}
		go ssh.DiscardRequests(reqs)
		hits.Add(1)
		relay(stream, up)
	})
	dir := t.TempDir()
	s := &config.SSH{Address: addr, User: "test", KnownHosts: filepath.Join(dir, "hosts")}
	trusted := host.PublicKey()
	if mode == "bad-host" {
		trusted = client.PublicKey()
	}
	line := knownhosts.Line([]string{addr}, trusted)
	if err := os.WriteFile(s.KnownHosts, []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode == "agent" {
		ring := agent.NewKeyring()
		if err := ring.Add(agent.AddedKey{PrivateKey: key}); err != nil {
			t.Fatal(err)
		}
		// Keep the path relative to stay within the macOS socket path limit.
		t.Chdir(dir)
		sock := listenOnce(t, "unix", "agent.sock", func(c net.Conn) { agent.ServeAgent(ring, c) })
		t.Setenv("SSH_AUTH_SOCK", sock)
		s.Agent = true
		return s
	}
	if mode == "bad-user" {
		key, _ = testSigner(t)
	}
	block, err := ssh.MarshalPrivateKey(key, "test")
	if mode == "encrypted" {
		s.KeyPassphraseEnv = "TEST_TUNNEL_PASSPHRASE"
		phrase := rand.Text()
		t.Setenv(s.KeyPassphraseEnv, phrase)
		block, err = ssh.MarshalPrivateKeyWithPassphrase(key, "test", []byte(phrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	s.KeyFile = filepath.Join(dir, "identity")
	if err := os.WriteFile(s.KeyFile, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	return s
}

// Trust the httptest loopback certificate only in the isolated subprocess. Leave system trust unchanged.
func TestRouteMatrix(t *testing.T) {
	if os.Getenv("ROUTE_TEST_CHILD") != "1" {
		path, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestRouteMatrix$", "-test.v", "-test.timeout=60s")
		temp := t.TempDir()
		cmd.Env = []string{"ROUTE_TEST_CHILD=1", "GODEBUG=x509usefallbackroots=1", "MYSQL_TEST_PORT=" + os.Getenv("MYSQL_TEST_PORT"), "TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp}
		if os.Getenv("MYSQL_TEST_PORT") != "" && os.Getenv("MYSQL_TEST_QUERY") == "1" {
			cmd.Env = append(cmd.Env, "MYSQL_TEST_USER="+os.Getenv("MYSQL_TEST_USER"), "MYSQL_TEST_PASSWORD="+os.Getenv("MYSQL_TEST_PASSWORD"), "MYSQL_TEST_QUERY=1")
		}
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "tunnel round trip")
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	x509.SetFallbackRoots(roots)
	cert := server.TLS.Certificates[0]
	matrix := func(t *testing.T, target string, check func(*testing.T, net.Conn)) {
		for _, kind := range []string{"direct", "socks5", "http-connect", "https-connect"} {
			for _, sshMode := range []string{"off", "verified", "unverified"} {
				jump := sshMode != "off"
				t.Run(fmt.Sprintf("%s/ssh=%s", kind, sshMode), func(t *testing.T) {
					var proxyHits, sshHits atomic.Int32
					p := config.Profile{Address: target}
					next := target
					if jump {
						mode := "key"
						if kind == "socks5" && runtime.GOOS != "windows" {
							mode = "agent"
						}
						if kind == "https-connect" {
							mode = "encrypted"
						}
						p.SSH = testJump(t, target, mode, &sshHits)
						if sshMode == "unverified" {
							p.SSH.KnownHosts = ""
						}
						next = p.SSH.Address
					}
					if kind != "direct" {
						p.Proxy = testProxy(t, kind, next, cert, &proxyHits, kind == "https-connect" || kind == "socks5" && jump)
					}
					dial, err := New(p)
					if err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
					defer cancel()
					conn, err := dial(ctx, "tcp", target)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
					// Count after SSH confirms the channel. A round trip ensures the forwarder has entered the relay.
					check(t, conn)
					if (proxyHits.Load() == 1) != (p.Proxy != nil) || (sshHits.Load() == 1) != jump {
						t.Fatal("unexpected route")
					}
				})
			}
		}
	}
	t.Run("TLS", func(t *testing.T) {
		matrix(t, server.Listener.Addr().String(), func(t *testing.T, c net.Conn) {
			client := tls.Client(c, &tls.Config{RootCAs: roots, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12})
			defer client.Close()
			if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(client), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != "tunnel round trip" {
				t.Fatal("bad tunnel response", err)
			}
		})
	})
	if port := os.Getenv("MYSQL_TEST_PORT"); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			t.Fatal("invalid test port")
		}
		t.Run("MySQLGreeting", func(t *testing.T) {
			matrix(t, net.JoinHostPort("127.0.0.1", port), func(t *testing.T, c net.Conn) {
				var packet [5]byte
				if _, err := io.ReadFull(c, packet[:]); err != nil {
					t.Fatal(err)
				}
				if packet[3] != 0 || packet[4] != 10 {
					t.Fatal("expected MySQL protocol 10 greeting")
				}
			})
		})
		if os.Getenv("MYSQL_TEST_QUERY") == "1" {
			t.Run("MySQLQuery", func(t *testing.T) {
				target := net.JoinHostPort("127.0.0.1", port)
				matrix(t, target, func(t *testing.T, c net.Conn) {
					cfg := mysql.NewConfig()
					cfg.User, cfg.Passwd = os.Getenv("MYSQL_TEST_USER"), os.Getenv("MYSQL_TEST_PASSWORD")
					if cfg.User == "" || cfg.Passwd == "" {
						t.Fatal("missing local MySQL settings")
					}
					cfg.Net, cfg.Addr, cfg.Logger = "tcp", target, &mysql.NopLogger{}
					// Return only established tunnels. Never let the driver fall back to a direct connection.
					cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return c, nil }
					connector, err := mysql.NewConnector(cfg)
					if err != nil {
						t.Fatal("invalid test connector")
					}
					db := sql.OpenDB(connector)
					defer db.Close()
					ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
					defer cancel()
					var value int
					if err := db.QueryRowContext(ctx, "SELECT ? + 1", 41).Scan(&value); err != nil || value != 42 {
						t.Fatal("MySQL login or bound query failed")
					}
				})
			})
		}
	}
	t.Run("failures", func(t *testing.T) {
		for _, failure := range []string{
			"bad-host", "bad-user", "wrong-target", "socks5", "https-connect",
			"wrong-hostname", "refused-proxy", "missing-secret", "proxy-before-ssh", "ssh-after-proxy",
		} {
			t.Run(failure, func(t *testing.T) {
				var hits, connections, proxyHits atomic.Int32
				t.Cleanup(func() {
					if hits.Load() != 0 || connections.Load() != 0 {
						t.Error("failed route still reached a forbidden hop")
					}
				})
				target := listenOnce(t, "tcp", "127.0.0.1:0", func(net.Conn) { connections.Add(1) })
				p := config.Profile{Address: target}
				switch failure {
				case "proxy-before-ssh":
					p.SSH = testJump(t, target, "key", &hits)
					p.Proxy = testProxy(t, "socks5", p.SSH.Address, cert, &proxyHits, true)
					t.Setenv(p.Proxy.PasswordEnv, "incorrect")
				case "ssh-after-proxy":
					p.SSH = testJump(t, target, "bad-host", &hits)
					p.Proxy = testProxy(t, "https-connect", p.SSH.Address, cert, &proxyHits, true)
				case "bad-host", "bad-user", "wrong-target":
					expected := target
					if failure == "wrong-target" {
						expected = "127.0.0.1:1"
					}
					p.SSH = testJump(t, expected, failure, &hits)
				case "socks5", "https-connect", "missing-secret":
					kind := failure
					if kind == "missing-secret" {
						kind = "socks5"
					}
					p.Proxy = testProxy(t, kind, target, cert, &hits, true)
					pass := "incorrect"
					if failure == "missing-secret" {
						pass = ""
					}
					t.Setenv(p.Proxy.PasswordEnv, pass)
				case "wrong-hostname":
					p.Proxy = testProxy(t, "https-connect", target, cert, &hits, false)
					p.Proxy.Address = strings.Replace(p.Proxy.Address, "127.0.0.1", "localhost", 1)
				case "refused-proxy":
					p.Proxy = &config.Proxy{Type: "http-connect", Address: listenOnce(t, "tcp", "127.0.0.1:0", func(c net.Conn) {
						http.ReadRequest(bufio.NewReader(c))
						io.WriteString(c, "HTTP/1.1 403 Forbidden\r\n\r\n")
					})}
				}
				dial, err := New(p)
				if failure == "missing-secret" {
					if err == nil {
						t.Fatal("empty secret accepted")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				c, err := dial(ctx, "tcp", target)
				if c != nil {
					c.Close()
				}
				if err == nil || c != nil {
					t.Fatal("failed hop was not rejected")
				}
				want := map[string]string{"bad-host": "SSH_HOST_KEY_FAILED", "bad-user": "SSH_AUTH_FAILED", "wrong-target": "SSH_FORWARD_FAILED", "socks5": "PROXY_AUTH_FAILED", "https-connect": "PROXY_AUTH_FAILED", "wrong-hostname": "PROXY_TLS_FAILED", "refused-proxy": "PROXY_CONNECT_REJECTED", "proxy-before-ssh": "PROXY_AUTH_FAILED", "ssh-after-proxy": "SSH_HOST_KEY_FAILED"}
				var failureInfo *Failure
				if !errors.As(err, &failureInfo) || failureInfo.Code != want[failure] {
					t.Errorf("expected %s, got %#v", want[failure], failureInfo)
				}
				if failure == "ssh-after-proxy" && (proxyHits.Load() != 1 || !strings.Contains(err.Error(), "SSH handshake")) {
					t.Fatal("expected SSH failure after proxy forwarding", err)
				}
				if failure == "proxy-before-ssh" && (proxyHits.Load() != 0 || !strings.Contains(err.Error(), "reach SSH jump host")) {
					t.Fatal("expected proxy failure before SSH", err)
				}
				if failure == "wrong-hostname" && !strings.Contains(err.Error(), "certificate") {
					t.Fatal("expected certificate failure", err)
				}
			})
		}
	})
}

func TestRouteCancellation(t *testing.T) {
	for _, kind := range []string{"http-connect", "https-connect", "socks5", "ssh"} {
		for _, timeout := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/timeout=%v", kind, timeout), func(t *testing.T) {
				accepted := make(chan struct{})
				stalled := listenOnce(t, "tcp", "127.0.0.1:0", func(c net.Conn) {
					close(accepted)
					io.Copy(io.Discard, c)
				})
				p := config.Profile{Address: "127.0.0.1:1"}
				if kind == "ssh" {
					p.SSH = testJump(t, p.Address, "key", new(atomic.Int32))
					p.SSH.Address = stalled
				} else {
					p.Proxy = &config.Proxy{Type: kind, Address: stalled}
				}
				dial, err := New(p)
				if err != nil {
					t.Fatal(err)
				}
				limit := 3 * time.Second
				if timeout {
					limit = 250 * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(t.Context(), limit)
				defer cancel()
				result := make(chan error, 1)
				go func() {
					c, err := dial(ctx, "tcp", p.Address)
					if c != nil {
						c.Close()
					}
					result <- err
				}()
				select {
				case <-accepted:
				case <-time.After(time.Second):
					t.Fatal("stalled peer never reached")
				}
				if !timeout {
					cancel()
				}
				select {
				case err := <-result:
					if err == nil {
						t.Fatal("unexpected success")
					}
				case <-time.After(2 * time.Second):
					t.Fatal("dial did not abort")
				}
			})
		}
	}
}

func TestMissingKnownHosts(t *testing.T) {
	_, err := sshDial(nil, config.SSH{KnownHosts: filepath.Join(t.TempDir(), "missing")})
	if err == nil || !strings.Contains(err.Error(), "load SSH known_hosts") {
		t.Fatal("missing host file must not disable verification", err)
	}
}

func TestCloseStalledSSHStream(t *testing.T) {
	target := listenOnce(t, "tcp", "127.0.0.1:0", func(c net.Conn) { io.Copy(io.Discard, c) })
	p := config.Profile{Address: target, SSH: testJump(t, target, "key", new(atomic.Int32))}
	dial, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c, err := dial(ctx, "tcp", target)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.Read(make([]byte, 1)); done <- err }()
	c.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("unexpected read")
		}
	case <-time.After(time.Second):
		t.Fatal("SSH read still blocked")
	}
}
