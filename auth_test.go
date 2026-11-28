package main

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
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
