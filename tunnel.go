package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// closeWrite closes only the write half of c, when the connection supports
// it (TCP does). The other side gets EOF but can keep sending in the other
// direction, so a response still on its way isn't cut off.
func closeWrite(c net.Conn) {
	v, ok := c.(interface{ CloseWrite() error })
	if !ok {
		return
	}

	v.CloseWrite()
}

// isReadTimeout reports whether err is a read that hit its deadline. In a
// tunnel only -tunnel-idle sets read deadlines, so that's an idle close; a
// write that times out (StallTimeout) is something else and doesn't count.
func isReadTimeout(err error) bool {
	var opErr *net.OpError

	if errors.As(err, &opErr) && opErr.Op == "read" && opErr.Timeout() {
		return true
	}

	return false
}

// notice wraps one of the tunnel's two sources and, whenever a Read brings
// data, pushes the read deadline of both connections TunnelIdle into the
// future. Both, because the deadline is shared: during a download only
// the target sends, and the copy reading from the quiet client must not
// time out while data is still flowing the other way. SetReadDeadline
// also moves the deadline of a Read already blocked in the other copy.
type notice struct {
	r      io.Reader
	client net.Conn
	up     net.Conn
	idle   time.Duration
}

// NewNotice returns a notice that reads from r and keeps client's and up's
// read deadlines idle ahead of the last data seen.
func NewNotice(r io.Reader, client, up net.Conn, idle time.Duration) *notice {
	return new(notice{r: r, client: client, up: up, idle: idle})
}

// Read reads from r and, if any bytes came, extends both deadlines. A Read
// that brings nothing, such as the timeout itself, extends nothing.
func (n *notice) Read(p []byte) (int, error) {
	nr, err := n.r.Read(p)

	if nr > 0 {
		idle := time.Now().Add(n.idle)

		n.client.SetReadDeadline(idle)
		n.up.SetReadDeadline(idle)
	}

	return nr, err
}

// tunnel serves a CONNECT: it dials req.Host ("host:port"; without a port
// the client gets 400; with a port outside ConnectPorts, 403 before anything
// is dialed), replies "200 Connection Established" and copies raw
// bytes in both directions until both sides are done. It never looks at the
// bytes, so the TLS session runs end to end between the client and the
// target.
//
// The upstream copy reads from br, not from client: br may already hold the
// start of the TLS handshake, sent together with the CONNECT line. When a
// copy finishes with a clean EOF, it closes only the write half of the
// other side. When a copy fails instead, for example a write that stalls
// for StallTimeout because the other side stopped reading, it closes both
// connections: the other copy is blocked in a Read that would otherwise
// wait forever. Tunnel reads have no timeout unless -tunnel-idle is set,
// because a browser tab can keep one open for a long time; with it, data in
// either direction keeps both sides open, and an idle close is logged once
// before the totals. handleConn closes client when tunnel returns.
func (p *Proxy) tunnel(client net.Conn, br *bufio.Reader, req *http.Request) {
	target := req.Host
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		writeError(client, http.StatusBadRequest, "CONNECT needs host:port")

		p.Log.HTTPError(http.MethodConnect, target, http.StatusBadRequest, err)

		return
	}

	if port == "" {
		msg := "missing port"

		writeError(client, http.StatusBadRequest, msg)

		p.Log.HTTPError(http.MethodConnect, target, http.StatusBadRequest, errors.New(msg))

		return
	}

	if !p.connectPortAllowed(port) {
		msg := fmt.Sprintf("CONNECT to port %s not allowed", port)

		writeError(client, http.StatusForbidden, msg)

		p.Log.HTTPError(http.MethodConnect, target, http.StatusForbidden, errors.New(msg))

		return
	}

	addr := net.JoinHostPort(host, port)

	up, err := p.dial(addr)
	if err != nil {
		status := statusForUpstreamError(err)

		if status == http.StatusForbidden {
			writeError(client, status, errForbiddenDestination.Error())
		} else {
			writeError(client, status, err.Error())
		}

		p.Log.HTTPError(req.Method, target, status, err)

		return
	}
	defer up.Close()

	upc := NewDeadlineConn(up, p.StallTimeout)

	if _, err := client.Write(fmt.Appendf([]byte{}, "HTTP/1.1 %d Connection Established\r\n\r\n", http.StatusOK)); err != nil {
		p.Log.Errorf("writing response to %s: %v", client.RemoteAddr(), err)

		return
	}

	p.Log.TunnelOpen(target)

	start := time.Now()

	var upBytes, downBytes int64
	var upErr, downErr error
	var wg sync.WaitGroup
	var downSrc io.Reader = upc
	var upSrc io.Reader = br

	if p.TunnelIdle > 0 {
		client.SetReadDeadline(time.Now().Add(p.TunnelIdle))
		up.SetReadDeadline(time.Now().Add(p.TunnelIdle))

		downSrc = NewNotice(upc, client, up, p.TunnelIdle)
		upSrc = NewNotice(br, client, up, p.TunnelIdle)
	}

	wg.Go(func() {
		downBytes, downErr = io.Copy(client, downSrc)
		if downErr != nil {
			client.Close()
			up.Close()

			return
		}

		closeWrite(client)
	})

	wg.Go(func() {
		upBytes, upErr = io.Copy(upc, upSrc)
		if upErr != nil {
			client.Close()
			up.Close()

			return
		}

		closeWrite(up)
	})

	wg.Wait()

	if isReadTimeout(upErr) || isReadTimeout(downErr) {
		p.Log.TunnelIdleClose(target, p.TunnelIdle)
	}

	p.Log.TunnelClosed(target, upBytes, downBytes, time.Since(start))
}
