package main

import "testing"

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
