package main

import (
	"strings"
	"testing"
)

func TestParseAllowFlag(t *testing.T) {
	cases := []struct {
		in   string
		want []string // String() of each network, in order
	}{
		{"10.0.0.0/8", []string{"10.0.0.0/8"}},
		{"192.168.40.0/24,127.0.0.1/32", []string{"192.168.40.0/24", "127.0.0.1/32"}},
		// Spaces after the comma are trimmed, and a bare IP is one address.
		{"10.0.0.0/8, 127.0.0.1", []string{"10.0.0.0/8", "127.0.0.1/32"}},
		{"::1", []string{"::1/128"}},
		{"2001:db8::/32", []string{"2001:db8::/32"}},
		// Host bits are dropped: net.ParseCIDR returns the network.
		{"192.168.40.5/24", []string{"192.168.40.0/24"}},
	}
	for _, c := range cases {
		nets, err := parseAllowFlag(c.in)
		if err != nil {
			t.Errorf("parseAllowFlag(%q) error = %v, want none", c.in, err)
			continue
		}
		got := make([]string, len(nets))
		for i, n := range nets {
			got[i] = n.String()
		}
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("parseAllowFlag(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseAllowFlagErrors(t *testing.T) {
	cases := []struct {
		in       string
		mentions string // text the error must contain, so the user sees which entry is wrong
	}{
		{"nope", "nope"},
		{"10.0.0.0/33", "10.0.0.0/33"},
		{"300.1.1.1", "300.1.1.1"},
		// An empty entry is an error, not a silent extra network: a trailing
		// comma usually means something was left out.
		{"10.0.0.0/8,", ""},
		{"10.0.0.0/8,,127.0.0.1", ""},
		{",", ""},
	}
	for _, c := range cases {
		nets, err := parseAllowFlag(c.in)
		if err == nil {
			t.Errorf("parseAllowFlag(%q) = %v, want an error", c.in, nets)
			continue
		}
		if !strings.Contains(err.Error(), c.mentions) {
			t.Errorf("parseAllowFlag(%q) error = %q, want it to mention %q", c.in, err, c.mentions)
		}
	}
}
