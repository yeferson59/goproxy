package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer that is safe to use from several
// goroutines: the proxy writes the log from each connection's goroutine
// while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startProxy starts a proxy on a free port of 127.0.0.1 and returns its
// address and its log.
func startProxy(t *testing.T, configure func(*Proxy)) (addr string, logs *syncBuffer) {
	t.Helper()
	return startProxyOn(t, "127.0.0.1:0", configure)
}

// startProxyOn is startProxy listening on laddr, for the tests that need
// another address, such as 0.0.0.0. The timeouts are shorter than the real
// ones, so a failing test doesn't hang for a minute; the tests of a timeout
// set their own, shorter still, in configure. The destination policy
// is off, because the test targets listen on 127.0.0.1 on random ports;
// the tests of the policy turn it back on in configure.
func startProxyOn(t *testing.T, laddr string, configure func(*Proxy)) (addr string, logs *syncBuffer) {
	t.Helper()
	ln, err := net.Listen("tcp", laddr)
	if err != nil {
		t.Fatal(err)
	}
	logs = &syncBuffer{}
	p := NewProxy(NewLogger(logs))
	p.DialTimeout = 2 * time.Second
	p.IdleTimeout = 5 * time.Second
	p.ResponseHeaderTimeout = 2 * time.Second
	p.StallTimeout = 2 * time.Second
	p.ConnectPorts = nil
	p.AllowPrivate = true
	if configure != nil {
		configure(p)
	}
	go p.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String(), logs
}

// proxyClient returns an http.Client that sends everything through the
// proxy. base lets it start from an already configured Transport (for
// example, the one that trusts an httptest.NewTLSServer certificate).
func proxyClient(t *testing.T, proxyAddr string, base *http.Transport) *http.Client {
	t.Helper()
	return proxyClientAuth(t, proxyAddr, nil, base)
}

// proxyClientAuth is proxyClient with credentials in the proxy URL, which is
// how a real client is told to authenticate: Go's Transport turns them into
// Proxy-Authorization on every proxied request and on CONNECT. A nil user
// sends none.
func proxyClientAuth(t *testing.T, proxyAddr string, user *url.Userinfo, base *http.Transport) *http.Client {
	t.Helper()
	var tr *http.Transport
	if base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	proxyURL, err := url.Parse("http://" + proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL.User = user
	tr.Proxy = http.ProxyURL(proxyURL)
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

// rawConn opens a bare TCP connection, to write HTTP by hand and see
// exactly what the proxy answers.
func rawConn(t *testing.T, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	t.Cleanup(func() { conn.Close() })
	return conn, bufio.NewReader(conn)
}

// closedAddr returns an address where nothing is listening: dialing it
// gives "connection refused".
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// waitForLog waits for substr to appear in the log. The proxy logs from
// another goroutine, sometimes after the client has already received the
// response.
func waitForLog(t *testing.T, logs *syncBuffer, substr string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), substr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("log doesn't contain %q; full log:\n%s", substr, logs.String())
}

// stallingTarget is a target that reads each request's headers, writes
// reply (which may be empty) and then holds the connection open without
// reading or writing anything else until the test ends: a server that
// hangs halfway through a response, or never answers at all.
func stallingTarget(t *testing.T, reply string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		ln.Close()
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				br := bufio.NewReader(conn)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if line == "\r\n" {
						break
					}
				}
				io.WriteString(conn, reply)
				<-done
			}()
		}
	}()
	return ln.Addr().String()
}

// readBody reads and closes a complete body.
func readBody(t *testing.T, r io.ReadCloser) string {
	t.Helper()
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	return string(b)
}

// expectClosed requires the other side to have closed the connection: the
// next byte has to be EOF.
func expectClosed(t *testing.T, br *bufio.Reader) {
	t.Helper()
	b, err := br.ReadByte()
	if !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF (connection closed), got byte %q, error %v", b, err)
	}
}
