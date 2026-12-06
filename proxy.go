package main

import (
	"errors"
	"net"
	"net/http"
	"syscall"
	"time"
)

// Proxy holds the configuration shared by every connection.
type Proxy struct {
	// Log receives one line per request or tunnel.
	Log *Logger
	// Verbose turns on the header dump at each hop (-v).
	Verbose bool
	// Auth holds the "user:password" every client must send in
	// Proxy-Authorization (-auth). Empty means authentication is off, which
	// is only safe while the proxy listens on 127.0.0.1.
	Auth string
	// Allow lists the networks clients may connect from (-allow). A
	// connection from any other address is closed before anything is read.
	// Empty means every client is allowed.
	Allow []*net.IPNet
	// ConnectPorts lists the ports a CONNECT may reach (-connect-ports).
	// Any other port gets 403 before anything is dialed, so the tunnel
	// can't be used to reach mail servers or other non-HTTPS services.
	// Empty means any port.
	ConnectPorts []int
	// AllowPrivate lets the proxy connect to loopback, private, link-local
	// and other non-public addresses, and to this host's own addresses
	// (-allow-private). When false, a client can't use the proxy to reach
	// the network it runs on or the cloud metadata service.
	AllowPrivate bool
	// DialTimeout limits how long dialing the target may take.
	DialTimeout time.Duration
	// IdleTimeout closes the connection to a client that doesn't send a new
	// request within that time.
	IdleTimeout time.Duration
	// MaxHeaderBytes caps the request line plus headers of each request. A
	// client that sends more gets 431, so it can't make the proxy buffer an
	// endless header block. Bodies and tunnel bytes don't count.
	MaxHeaderBytes int
	// ResponseHeaderTimeout limits how long the target may take to send its
	// response headers once the request has been written. A target that
	// accepts the connection and never answers would otherwise hold the
	// client and a goroutine forever. It doesn't cover the body.
	ResponseHeaderTimeout time.Duration
	// StallTimeout limits how long a single read or write that moves data
	// may block: writes to the client and to the target, and reads of the
	// request and response bodies. Each read or write renews it, so a long
	// transfer that keeps moving is never cut, but one that stops for this
	// long is. Tunnel reads are exempt: an open tunnel may sit idle for a
	// long time.
	StallTimeout time.Duration
	// MaxConns caps the client connections served at once (-max-conns).
	// When it's reached, a new connection gets 503 and is closed, so a
	// flood of connections can't use up the host's file descriptors and
	// memory. Idle keep-alive connections and open tunnels hold a slot.
	// Zero means no limit.
	MaxConns int
	// TunnelIdle closes a CONNECT tunnel when no data moves in either
	// direction for this long (-tunnel-idle). Data in either direction
	// keeps both sides open, so a long download where the client sends
	// nothing isn't cut. Zero, the default, means a tunnel is never closed
	// for being idle: a browser tab can keep one open for hours.
	TunnelIdle time.Duration
	// Dial replaces the connection to the target. When nil, real TCP is
	// used. Tests swap it to simulate failures that are hard to trigger,
	// such as a timeout.
	Dial func(addr string) (net.Conn, error)
}

// NewProxy creates a Proxy with the defaults: CONNECT only to port 443,
// 10 s to dial the target, 60 s of client inactivity between requests,
// 64 KB of request line plus headers, 30 s for the target's response
// headers, 30 s for any read or write to stall and 512 concurrent client
// connections.
func NewProxy(log *Logger) *Proxy {
	return new(Proxy{
		Log:                   log,
		ConnectPorts:          []int{443},
		DialTimeout:           10 * time.Second,
		IdleTimeout:           60 * time.Second,
		MaxHeaderBytes:        64 << 10,
		ResponseHeaderTimeout: 30 * time.Second,
		StallTimeout:          30 * time.Second,
		MaxConns:              512,
	})
}

// dial opens the TCP connection to the target addr ("host:port"). The
// destination policy runs as the dialer's Control hook, on each resolved IP
// right before connect(), so a refused address is never connected to.
func (p *Proxy) dial(addr string) (net.Conn, error) {
	if p.Dial != nil {
		return p.Dial(addr)
	}

	dialer := net.Dialer{
		Timeout: p.DialTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			return p.checkDestination(address)
		},
	}

	return dialer.Dial("tcp", addr)
}

// statusForUpstreamError maps a failure to reach or talk to the target to
// the status code the client sees: 403 if the destination policy refused
// the address, 504 if dialing, writing the request or waiting for the
// response headers timed out, 502 for everything else (DNS, connection
// refused, network unreachable, an invalid response).
func statusForUpstreamError(err error) int {
	// net.Error is the interface Go's network errors implement.
	// Timeout() tells "the target didn't answer in time" apart from "the
	// target said no" or "the name doesn't exist".
	var netErr net.Error

	if errors.Is(err, errForbiddenDestination) {
		return http.StatusForbidden
	}

	if errors.As(err, &netErr) && netErr.Timeout() {
		return http.StatusGatewayTimeout
	}

	return http.StatusBadGateway
}
