package main

import (
	"errors"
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
