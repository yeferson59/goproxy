package main

import (
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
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

// mustNets parses CIDRs with net.ParseCIDR directly, so the allowed tests
// don't depend on parseAllowFlag.
func mustNets(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	nets := make([]*net.IPNet, len(cidrs))
	for i, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatalf("net.ParseCIDR(%q): %v", c, err)
		}
		nets[i] = n
	}
	return nets
}

func TestAllowed(t *testing.T) {
	// tcp is a client address as Accept reports it; the port doesn't matter.
	tcp := func(ip net.IP) net.Addr { return &net.TCPAddr{IP: ip, Port: 51234} }

	cases := []struct {
		name  string
		allow []string
		addr  net.Addr
		want  bool
	}{
		{"empty list", nil, tcp(net.ParseIP("203.0.113.9")), true},
		{"IPv4 inside", []string{"192.168.40.0/24"}, tcp(net.ParseIP("192.168.40.5").To4()), true},
		{"IPv4 outside", []string{"192.168.40.0/24"}, tcp(net.ParseIP("192.168.41.5").To4()), false},
		// A proxy on 0.0.0.0 sees IPv4 clients in this 16-byte form.
		{"IPv4-mapped inside", []string{"192.168.40.0/24"}, tcp(net.ParseIP("::ffff:192.168.40.5")), true},
		{"second network", []string{"10.0.0.0/8", "127.0.0.1/32"}, tcp(net.ParseIP("127.0.0.1")), true},
		{"IPv6 inside", []string{"::1/128"}, tcp(net.ParseIP("::1")), true},
		{"IPv6 outside", []string{"::1/128"}, tcp(net.ParseIP("::2")), false},
		// Loopback isn't implied: a client using localhost may arrive as ::1.
		{"localhost over IPv6", []string{"127.0.0.1/32"}, tcp(net.ParseIP("::1")), false},
		{"IPv4 vs IPv6-only list", []string{"2001:db8::/32"}, tcp(net.ParseIP("192.168.40.5")), false},
		// Fails closed: no IP to check means refused.
		{"not TCP", []string{"127.0.0.1/32"}, &net.UnixAddr{Name: "/tmp/x", Net: "unix"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := NewProxy(NewLogger(io.Discard))
			p.Allow = mustNets(t, c.allow...)
			if got := p.allowed(c.addr); got != c.want {
				t.Errorf("allowed(%v) with Allow %v = %v, want %v", c.addr, c.allow, got, c.want)
			}
		})
	}
}

// --- Refusal in Serve ---

// The refusal tests set a 1 s read deadline before reading, so a missing
// check fails fast instead of waiting for the 5 s idle timeout to close the
// connection.

func TestAllowServesListedClient(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.Allow = mustNets(t, "127.0.0.1/32") })

	resp, err := proxyClient(t, addr, nil).Get(o.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp.Body); body != "home" {
		t.Errorf("body = %q, want %q", body, "home")
	}
}

func TestAllowRefusesOtherClients(t *testing.T) {
	addr, logs := startProxy(t, func(p *Proxy) { p.Allow = mustNets(t, "10.0.0.0/8") })
	conn, br := rawConn(t, addr)
	conn.SetReadDeadline(time.Now().Add(time.Second))

	// Closed without a response: a 403 would confirm there's a proxy here.
	expectClosed(t, br)
	waitForLog(t, logs, "connection from 127.0.0.1:")
	waitForLog(t, logs, "refused: not in -allow")
}

func TestAllowRefusedNeverReachesTarget(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.Allow = mustNets(t, "10.0.0.0/8") })
	conn, br := rawConn(t, addr)
	conn.SetReadDeadline(time.Now().Add(time.Second))

	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\n\r\n")
	// EOF if the proxy closed before the request arrived; a reset if it
	// closed with the request unread. Either way, no response.
	if b, err := br.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("want the connection closed with no response, got byte %q, error %v", b, err)
	}
	if uri, _ := o.last(); uri != "" {
		t.Errorf("the target received %q; a refused client must never reach it", uri)
	}
}

func TestAllowKeepsServingAfterRefusal(t *testing.T) {
	addr, logs := startProxy(t, func(p *Proxy) { p.Allow = mustNets(t, "10.0.0.0/8") })

	// If Serve stopped after a refusal, the listener would be closed and the
	// second dial would fail.
	for range 2 {
		conn, br := rawConn(t, addr)
		conn.SetReadDeadline(time.Now().Add(time.Second))
		expectClosed(t, br)
	}

	const refused = "refused: not in -allow"
	deadline := time.Now().Add(2 * time.Second)
	for strings.Count(logs.String(), refused) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := strings.Count(logs.String(), refused); n != 2 {
		t.Errorf("%q appears %d times in the log, want 2; full log:\n%s", refused, n, logs.String())
	}
}

func TestAllowWithAuth(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) {
		p.Allow = mustNets(t, "127.0.0.1/32")
		p.Auth = "user:pass"
	})
	conn, br := rawConn(t, addr)

	// Passing the allowlist doesn't skip authentication: both apply.
	io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\n\r\n")
	expect407(t, br, "GET")
}

func TestAllowDualStack(t *testing.T) {
	o := newOrigin(t)
	// On 0.0.0.0, Go opens a dual-stack socket where it can, and an IPv4
	// client arrives as ::ffff:127.0.0.1. It must still match 127.0.0.1/32.
	addr, logs := startProxyOn(t, "0.0.0.0:0", func(p *Proxy) { p.Allow = mustNets(t, "127.0.0.1/32") })
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := proxyClient(t, net.JoinHostPort("127.0.0.1", port), nil).Get(o.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	readBody(t, resp.Body)
	if strings.Contains(logs.String(), "refused") {
		t.Errorf("a client from 127.0.0.1 was refused on 0.0.0.0; log:\n%s", logs.String())
	}
}
