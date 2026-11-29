package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// parseAuthFlag validates the value of -auth and returns it as the
// "user:password" string Proxy.Auth expects.
//
// It rejects a value with no ':', an empty user or an empty password, so a
// typo or an unset variable (-auth "admin:$PASS") stops the proxy at startup
// instead of leaving it locked or protected by an empty password. The
// password may contain ':': RFC 7617 only forbids it in the user, so
// everything after the first ':' belongs to the password.
func parseAuthFlag(s string) (string, error) {
	user, pass, found := strings.Cut(s, ":")
	if !found || user == "" || pass == "" {
		return "", errors.New("want user:password, with a non-empty user and password")
	}

	return s, nil
}

// The two ways a request can fail authentication. The log tells them apart:
// missing credentials are normal (a browser's first try, before it asks the
// user), invalid ones are worth a look.
var (
	errMissingCredentials = errors.New("missing credentials")
	errBadCredentials     = errors.New("invalid credentials")
)

// checkAuth reports whether req carries the credentials in p.Auth in its
// Proxy-Authorization header (Basic scheme). It returns nil when they match
// or when authentication is off, errMissingCredentials when the header is
// absent or empty, and errBadCredentials for anything else.
func (p *Proxy) checkAuth(req *http.Request) error {
	if p.Auth == "" {
		return nil
	}

	proxyAuthorization := req.Header.Get("Proxy-Authorization")
	if proxyAuthorization == "" {
		return errMissingCredentials
	}

	scheme, credentials, _ := strings.Cut(proxyAuthorization, " ")
	if credentials == "" {
		return errBadCredentials
	}

	if !strings.EqualFold(strings.TrimSpace(scheme), "basic") {
		return errBadCredentials
	}

	credentials = strings.TrimSpace(credentials)
	if credentials == "" {
		return errBadCredentials
	}

	inputData, err := base64.StdEncoding.DecodeString(credentials)
	if err != nil {
		return errBadCredentials
	}

	shaInput, shaAuth := sha256.Sum256(inputData), sha256.Sum256([]byte(p.Auth))

	isShaValid := subtle.ConstantTimeCompare(shaInput[:], shaAuth[:])

	if isShaValid == 0 {
		return errBadCredentials
	}

	return nil
}

// writeAuthRequired writes a 407 asking the client for Basic credentials in
// the "goproxy" realm. It lives apart from writeError because only this
// answer carries Proxy-Authenticate, and writeError keeps its signature for
// its other callers. Like any error answer it says Connection: close, since
// an unread request body may still be in the buffer.
func writeAuthRequired(w io.Writer) error {
	msg := "proxy authentication required"
	if _, err := fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nProxy-Authenticate: Basic realm=\"goproxy\"\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", http.StatusProxyAuthRequired, http.StatusText(http.StatusProxyAuthRequired), len(msg), msg); err != nil {
		return err
	}

	return nil
}
