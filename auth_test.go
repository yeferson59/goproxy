package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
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
