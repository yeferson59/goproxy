package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseAuthFlag(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"user:pass", "user:pass", false},
		// RFC 7617 forbids ':' in the user, not in the password.
		{"user:pa:ss", "user:pa:ss", false},
		{"userpass", "", true},
		{":pass", "", true},
		// What -auth "admin:$PASS" gives when PASS isn't set: the proxy must
		// refuse to start instead of accepting an empty password.
		{"user:", "", true},
	}
	for _, c := range cases {
		got, err := parseAuthFlag(c.in)
		if (err != nil) != c.wantErr {
			t.Errorf("parseAuthFlag(%q) error = %v, want error: %v", c.in, err, c.wantErr)
			continue
		}
		if err == nil && got != c.want {
			t.Errorf("parseAuthFlag(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// basicAuth builds a Proxy-Authorization value the way clients do:
// "Basic " plus user:password in base64.
func basicAuth(userpass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(userpass))
}

func TestCheckAuth(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	const none = "\x00none" // marker: the request has no Proxy-Authorization at all

	cases := []struct {
		name   string
		auth   string
		header string
		want   error
	}{
		{"auth off", "", none, nil},
		{"missing", "user:pass", none, errMissingCredentials},
		{"empty value", "user:pass", "", errMissingCredentials},
		{"scheme only", "user:pass", "Basic", errBadCredentials},
		{"bearer", "user:pass", "Bearer " + b64("user:pass"), errBadCredentials},
		// Auth schemes are case-insensitive (RFC 9110 §11.1).
		{"lowercase scheme", "user:pass", "basic " + b64("user:pass"), nil},
		{"uppercase scheme", "user:pass", "BASIC " + b64("user:pass"), nil},
		{"extra spaces", "user:pass", "Basic   " + b64("user:pass"), nil},
		{"invalid base64", "user:pass", "Basic !!!", errBadCredentials},
		{"no colon", "user:pass", basicAuth("userpass"), errBadCredentials},
		{"wrong user", "user:pass", basicAuth("admin:pass"), errBadCredentials},
		{"wrong password", "user:pass", basicAuth("user:nope"), errBadCredentials},
		{"shorter password", "user:pass", basicAuth("user:pas"), errBadCredentials},
		{"correct", "user:pass", basicAuth("user:pass"), nil},
		{"colon in password", "user:pa:ss", basicAuth("user:pa:ss"), nil},
		{"non-ASCII", "jeffer:contraseña", basicAuth("jeffer:contraseña"), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := NewProxy(NewLogger(io.Discard))
			p.Auth = c.auth
			req := &http.Request{Header: http.Header{}}
			if c.header != none {
				req.Header.Set("Proxy-Authorization", c.header)
			}
			if got := p.checkAuth(req); !errors.Is(got, c.want) {
				t.Errorf("checkAuth with %q = %v, want %v", c.header, got, c.want)
			}
		})
	}
}

func TestWriteAuthRequired(t *testing.T) {
	const body = "proxy authentication required"
	var buf bytes.Buffer
	if err := writeAuthRequired(&buf); err != nil {
		t.Fatalf("writeAuthRequired: %v", err)
	}
	if !strings.HasPrefix(buf.String(), "HTTP/1.1 407 Proxy Authentication Required\r\n") {
		t.Fatalf("status line: %q", buf.String())
	}
	raw := buf.String()
	resp, err := http.ReadResponse(bufio.NewReader(&buf), nil)
	if err != nil {
		t.Fatalf("http.ReadResponse can't parse the response: %v\nraw: %q", err, raw)
	}
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Errorf("StatusCode = %d, want 407", resp.StatusCode)
	}
	if got := resp.Header.Get("Proxy-Authenticate"); got != `Basic realm="goproxy"` {
		t.Errorf("Proxy-Authenticate = %q, want %q", got, `Basic realm="goproxy"`)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if resp.ContentLength != int64(len(body)) {
		t.Errorf("ContentLength = %d, want %d", resp.ContentLength, len(body))
	}
	if !resp.Close {
		t.Errorf("missing Connection: close")
	}
	if got := readBody(t, resp.Body); got != body {
		t.Errorf("body = %q, want %q", got, body)
	}
}

// --- Authentication in handleConn ---

// expect407 reads a response and requires the 407 that asks for Basic
// credentials, with Connection: close.
func expect407(t *testing.T, br *bufio.Reader, method string) {
	t.Helper()
	resp := readResponse(t, br, method)
	readBody(t, resp.Body)
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("StatusCode = %d, want 407", resp.StatusCode)
	}
	if got := resp.Header.Get("Proxy-Authenticate"); got != `Basic realm="goproxy"` {
		t.Errorf("Proxy-Authenticate = %q, want %q", got, `Basic realm="goproxy"`)
	}
	if !resp.Close {
		t.Errorf("missing Connection: close")
	}
}

func TestAuthForwardMissing407(t *testing.T) {
	o := newOrigin(t)
	addr, logs := startProxy(t, func(p *Proxy) { p.Auth = "user:pass" })
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\n\r\n")
	expect407(t, br, "GET")
	expectClosed(t, br)

	if uri, _ := o.last(); uri != "" {
		t.Errorf("the target received %q; it must not be contacted without credentials", uri)
	}
	waitForLog(t, logs, "407  missing credentials")
	// Same target as the lines forward writes (the full URL), so a 407 and a
	// 200 for the same address read alike in the log.
	if !strings.Contains(logs.String(), "GET     "+o.URL+"/") {
		t.Errorf("the 407 line should name the full URL %q; log:\n%s", o.URL+"/", logs.String())
	}
}

func TestAuthForwardWrongPassword407(t *testing.T) {
	o := newOrigin(t)
	addr, logs := startProxy(t, func(p *Proxy) { p.Auth = "user:pass" })
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\nProxy-Authorization: "+basicAuth("user:nope")+"\r\n\r\n")
	expect407(t, br, "GET")
	expectClosed(t, br)

	if uri, _ := o.last(); uri != "" {
		t.Errorf("the target received %q; it must not be contacted with a wrong password", uri)
	}
	waitForLog(t, logs, "407  invalid credentials")
}

func TestAuthForwardCorrect(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.Auth = "user:pass" })
	client := proxyClientAuth(t, addr, url.UserPassword("user", "pass"), nil)

	resp, err := client.Get(o.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp.Body); body != "home" {
		t.Errorf("body = %q, want %q", body, "home")
	}
	// The credentials are for the proxy: the target must never see them.
	if _, h := o.last(); h.Get("Proxy-Authorization") != "" {
		t.Errorf("the target received Proxy-Authorization: %q", h.Get("Proxy-Authorization"))
	}
}

func TestAuthConnectMissing407(t *testing.T) {
	var dials atomic.Int32
	addr, logs := startProxy(t, func(p *Proxy) {
		p.Auth = "user:pass"
		p.Dial = func(string) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("should not dial anywhere")
		}
	})
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	expect407(t, br, "CONNECT")
	expectClosed(t, br)

	if n := dials.Load(); n != 0 {
		t.Errorf("the proxy dialed %d times; it must not dial without credentials", n)
	}
	waitForLog(t, logs, "CONNECT example.com:443")
	waitForLog(t, logs, "407  missing credentials")
}

func TestAuthConnectCorrect(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello over https")
	}))
	t.Cleanup(srv.Close)
	addr, logs := startProxy(t, func(p *Proxy) { p.Auth = "user:pass" })
	client := proxyClientAuth(t, addr, url.UserPassword("user", "pass"), srv.Client().Transport.(*http.Transport))

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp.Body); body != "hello over https" {
		t.Errorf("body = %q, want %q", body, "hello over https")
	}
	waitForLog(t, logs, "tunnel open")
}

// The check runs on every request, not once per connection: credentials on
// the first request don't open the door for the next one.
func TestAuthPerRequest(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.Auth = "user:pass" })
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\nProxy-Authorization: "+basicAuth("user:pass")+"\r\n\r\n")
	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("first request: StatusCode = %d, want 200", resp.StatusCode)
	}
	if resp.Close {
		t.Fatalf("first request: proxy sent Connection: close, but the client didn't ask for it")
	}

	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\n\r\n")
	expect407(t, br, "GET")
	expectClosed(t, br)
}

func TestAuthLogNeverHasPassword(t *testing.T) {
	o := newOrigin(t)
	addr, logs := startProxy(t, func(p *Proxy) {
		p.Auth = "user:hunter2"
		p.Verbose = true
	})
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\nProxy-Authorization: "+basicAuth("user:hunter2")+"\r\n\r\n")
	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("correct password: StatusCode = %d, want 200", resp.StatusCode)
	}

	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\nProxy-Authorization: "+basicAuth("user:wrongpass")+"\r\n\r\n")
	expect407(t, br, "GET")

	waitForLog(t, logs, "Proxy-Authorization: Basic [redacted]")
	waitForLog(t, logs, "407  invalid credentials")
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, secret := range []string{"hunter2", "wrongpass", b64("user:hunter2"), b64("user:wrongpass")} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("log contains %q; full log:\n%s", secret, logs.String())
		}
	}
}

// A Go client takes the password from the proxy URL and encodes it as UTF-8,
// so the check must compare bytes, not assume ASCII.
func TestAuthNonASCIIPassword(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.Auth = "jeffer:contraseña" })
	client := proxyClientAuth(t, addr, url.UserPassword("jeffer", "contraseña"), nil)

	resp, err := client.Get(o.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	readBody(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
}
