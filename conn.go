package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Serve accepts connections on ln and handles each one in its own
// goroutine, so a slow or idle client never holds up the others.
//
// When Accept fails with net.ErrClosed, Serve returns nil: closing the
// listener is how the proxy shuts down on Ctrl+C. Any other error is
// returned.
//
// A client outside -allow is refused before it gets a goroutine or a
// single byte is read from it. The connection is closed without an
// answer: any response, even a 403, would tell a scanner there is a
// proxy on this port.
//
// With MaxConns set, each served client holds a slot in a semaphore
// channel until handleConn returns. When every slot is taken, a new client
// gets 503 and is closed right away; the accept loop never waits for a
// slot, so it keeps answering. The 503 has a short write deadline, so a
// client that doesn't read can't stall the loop either.
func (p *Proxy) Serve(ln net.Listener) error {
	defer ln.Close()

	sem := make(chan struct{}, p.MaxConns)

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}

			return err
		}

		if !p.allowed(conn.RemoteAddr()) {
			p.Log.Errorf("connection from %s refused: not in -allow", conn.RemoteAddr())

			conn.Close()

			continue
		}

		if p.MaxConns == 0 {
			go p.handleConn(conn)

			continue
		}

		select {
		case sem <- struct{}{}:
			go func() {
				defer func() {
					<-sem
				}()

				p.handleConn(conn)
			}()
		default:
			conn.SetWriteDeadline(time.Now().Add(time.Second))

			writeError(conn, http.StatusServiceUnavailable, "too many connections")

			p.Log.Errorf("connection from %s refused: -max-conns %d reached", conn.RemoteAddr(), p.MaxConns)

			conn.Close()

			continue
		}
	}
}

// handleConn serves one client from start to finish, then closes the
// connection.
//
// A single bufio.Reader serves the whole connection, because it may already
// hold bytes that come after the current request: the next request, or the
// start of a TLS handshake after a CONNECT. Each request gets p.IdleTimeout
// to arrive. Once it's read, that deadline is cleared and the connection's
// deadlineConn takes over: while forwarding, every read and write renews
// StallTimeout, so a slow body is fine as long as it keeps moving; in a
// tunnel only writes do, because a tunnel may sit idle. The read renewal
// is switched off again before waiting for the next request, or it would
// replace IdleTimeout.
//
// A CONNECT hands the connection over to the tunnel, since it no longer
// speaks HTTP after that. Any other method is forwarded, and the loop goes
// on while forward reports that the connection can stay open.
//
// A client that hangs up or stays idle is closed without logging: browsers
// open spare connections and drop them. A request line plus headers over
// MaxHeaderBytes gets a 431; the budget is checked first, because running
// out of it looks like a hang-up (io.EOF) to http.ReadRequest. Any other
// read error gets a 400.
//
// Authentication is checked on every request, before choosing between
// forward and tunnel, so neither path can skip it and credentials on one
// request don't carry over to the next.
func (p *Proxy) handleConn(client net.Conn) {
	dc := NewDeadlineConn(client, p.StallTimeout)
	lim := NewHeaderLimiter(dc)
	buf := bufio.NewReader(lim)

	defer dc.Close()

	for {
		dc.readTimeout = 0
		dc.SetReadDeadline(time.Now().Add(p.IdleTimeout))
		lim.setLimit(int64(p.MaxHeaderBytes) + 4096)

		req, err := readRequest(buf)
		if err != nil {
			if lim.spent() {
				writeError(dc, http.StatusRequestHeaderFieldsTooLarge, "request headers too large")

				p.Log.Errorf("request from %s: headers over %d bytes", dc.RemoteAddr(), p.MaxHeaderBytes)

				return
			}

			var netErr net.Error
			isTimeout := errors.As(err, &netErr) && netErr.Timeout()

			if errors.Is(err, io.EOF) || isTimeout {
				return
			}

			p.Log.Errorf("malformed request from %s: %v", dc.RemoteAddr(), err)

			writeError(dc, http.StatusBadRequest, "malformed request")

			return
		}

		lim.setUnlimited()
		dc.SetReadDeadline(time.Time{})

		target := req.Host

		isNotConnect := req.Method != http.MethodConnect

		if isNotConnect {
			target = req.URL.String()
		}

		if err := p.checkAuth(req); err != nil {
			writeAuthRequired(dc)

			p.Log.HTTPError(req.Method, target, http.StatusProxyAuthRequired, err)

			return
		}

		if isNotConnect {
			dc.readTimeout = p.StallTimeout

			if !p.forward(dc, req) {
				return
			}
		} else {
			dc.readTimeout = 0

			p.tunnel(dc, buf, req)

			return
		}
	}
}

// readRequest reads one HTTP request from br. It's the only place where the
// client's HTTP is parsed, so it can later be swapped for a hand-written
// parser without touching the rest.
func readRequest(br *bufio.Reader) (*http.Request, error) {
	return http.ReadRequest(br)
}

// writeError writes a complete error response by hand: the status line,
// Content-Type, Content-Length and Connection: close headers, a blank line
// and msg as the body. Every line ends in \r\n.
//
// The proxy always closes the client connection after an error response:
// part of the request body may still be unread in the buffer, and reading
// it as the next request would be worse.
func writeError(w io.Writer, status int, msg string) error {
	if _, err := fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", status, http.StatusText(status), len(msg), msg); err != nil {
		return err
	}

	return nil
}
