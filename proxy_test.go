package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"testing"
	"time"
)

func TestNewProxyDefaults(t *testing.T) {
	log := NewLogger(io.Discard)
	p := NewProxy(log)
	if p.Log != log {
		t.Errorf("Log isn't the logger passed in")
	}
	if p.DialTimeout != 10*time.Second {
		t.Errorf("DialTimeout = %v, want 10s", p.DialTimeout)
	}
	if p.IdleTimeout != 60*time.Second {
		t.Errorf("IdleTimeout = %v, want 60s", p.IdleTimeout)
	}
	if p.MaxHeaderBytes != 64<<10 {
		t.Errorf("MaxHeaderBytes = %d, want %d (64 KB)", p.MaxHeaderBytes, 64<<10)
	}
	if p.ResponseHeaderTimeout != 30*time.Second {
		t.Errorf("ResponseHeaderTimeout = %v, want 30s", p.ResponseHeaderTimeout)
	}
	if p.StallTimeout != 30*time.Second {
		t.Errorf("StallTimeout = %v, want 30s", p.StallTimeout)
	}
	if p.MaxConns != 512 {
		t.Errorf("MaxConns = %d, want 512", p.MaxConns)
	}
	if p.TunnelIdle != 0 {
		t.Errorf("TunnelIdle = %v, want 0 (idle tunnels stay open by default)", p.TunnelIdle)
	}
	if p.Verbose {
		t.Errorf("Verbose should start as false")
	}
	if p.Dial != nil {
		t.Errorf("Dial should start as nil")
	}
	if p.Auth != "" {
		t.Errorf("Auth = %q, want empty (authentication off by default)", p.Auth)
	}
	if len(p.Allow) != 0 {
		t.Errorf("Allow = %v, want empty (every client allowed by default)", p.Allow)
	}
	if !slices.Equal(p.ConnectPorts, []int{443}) {
		t.Errorf("ConnectPorts = %v, want [443] (CONNECT only to HTTPS by default)", p.ConnectPorts)
	}
	if p.AllowPrivate {
		t.Errorf("AllowPrivate should start as false (non-public destinations refused by default)")
	}
}

func TestStatusForUpstreamError(t *testing.T) {
	timeout := &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	dns := &net.DNSError{Err: "no such host", Name: "nothere.invalid", IsNotFound: true}
	// What the dialer returns when Control refuses the address: the policy's
	// error inside a *net.OpError.
	forbidden := &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("127.0.0.1 is loopback: %w", errForbiddenDestination)}
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"timeout", timeout, 504},
		{"dns", dns, 502},
		{"connection refused", errors.New("connection refused"), 502},
		{"forbidden destination", forbidden, 403},
		// What a read past the response-header deadline returns.
		{"read timeout", &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, 504},
	}
	for _, c := range cases {
		if got := statusForUpstreamError(c.err); got != c.want {
			t.Errorf("%s: statusForUpstreamError = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestDialUsesInjectedFunc(t *testing.T) {
	sentinel := errors.New("test dial")
	p := NewProxy(NewLogger(io.Discard))
	p.Dial = func(addr string) (net.Conn, error) { return nil, sentinel }
	if _, err := p.dial("x:1"); !errors.Is(err, sentinel) {
		t.Fatalf("dial returned %v, want the injected function's error", err)
	}
}

func TestDialDefault(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	p := NewProxy(NewLogger(io.Discard))
	// The listener is on loopback, which the destination policy refuses.
	p.AllowPrivate = true
	conn, err := p.dial(ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.Close()
}
