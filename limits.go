package main

import (
	"io"
	"math"
	"net"
	"time"
)

// headerLimiter sits between the client connection and handleConn's
// bufio.Reader and counts the bytes bufio pulls from the socket. While a
// request's line and headers are being read it has a budget; once the
// budget is spent it reports io.EOF, so http.ReadRequest stops instead of
// buffering an endless header block. After the headers it is unlimited,
// because bodies and tunnel bytes go through the same bufio.Reader.
//
// It works below bufio on purpose: a new reader per request would lose the
// bytes bufio has already buffered, such as the next pipelined request or
// the TLS handshake sent right after a CONNECT. http.Server does the same
// with its connReader.
type headerLimiter struct {
	r      io.Reader
	remain int64
}

// NewHeaderLimiter returns a headerLimiter over r. Its budget starts spent:
// handleConn sets one with setLimit before each request.
func NewHeaderLimiter(r io.Reader) *headerLimiter {
	return new(headerLimiter{r: r})
}

// Read reads from r, but never more than the bytes left in the budget.
// With the budget spent it returns 0, io.EOF without touching r.
func (l *headerLimiter) Read(p []byte) (int, error) {
	if l.remain <= 0 {
		return 0, io.EOF
	}

	if l.remain < int64(len(p)) {
		p = p[:l.remain]
	}

	n, err := l.r.Read(p)

	l.remain -= int64(n)

	return n, err
}

// setLimit starts a new budget of n bytes. handleConn calls it before each
// request, so every request on a keep-alive connection gets the full
// budget.
func (l *headerLimiter) setLimit(n int64) {
	l.remain = n
}

// setUnlimited lifts the budget once a request's headers have been read.
func (l *headerLimiter) setUnlimited() {
	l.remain = math.MaxInt64
}

// spent reports whether the budget ran out. handleConn asks it when
// reading a request fails, to tell "headers too large" (431) apart from a
// client that simply hung up.
func (l *headerLimiter) spent() bool {
	if l.remain <= 0 {
		return true
	}

	return false
}

// deadlineConn is a net.Conn that renews its read or write deadline right
// before each Read or Write, so the connection fails only when no data
// moves for the timeout, not when a large transfer simply takes long. A
// zero timeout leaves that deadline alone, so the code that owns the
// connection can still set an absolute one, such as handleConn's
// IdleTimeout or forward's ResponseHeaderTimeout.
//
// The timeouts change with the phase of the connection, by assigning the
// fields. That happens only in the goroutine that owns the connection,
// before any copy goroutines start.
type deadlineConn struct {
	net.Conn
	readTimeout  time.Duration // 0: Read leaves the deadline alone
	writeTimeout time.Duration // 0: Write leaves the deadline alone
}

// NewDeadlineConn wraps c with writes renewing writeTimeout and reads left
// alone; the owner turns read renewal on by setting readTimeout.
func NewDeadlineConn(c net.Conn, writeTimeout time.Duration) *deadlineConn {
	return new(deadlineConn{Conn: c, writeTimeout: writeTimeout})
}

// Read renews the read deadline when readTimeout is set, then reads.
func (c *deadlineConn) Read(p []byte) (int, error) {
	if c.readTimeout == 0 {
		return c.Conn.Read(p)
	}

	c.SetReadDeadline(time.Now().Add(c.readTimeout))

	return c.Conn.Read(p)
}

// Write renews the write deadline when writeTimeout is set, then writes.
func (c *deadlineConn) Write(p []byte) (int, error) {
	if c.writeTimeout == 0 {
		return c.Conn.Write(p)
	}

	c.SetWriteDeadline(time.Now().Add(c.writeTimeout))

	return c.Conn.Write(p)
}

// CloseWrite closes only the write half when the wrapped connection
// supports it (TCP does). It has to be spelled out: embedding net.Conn
// promotes only the interface's methods, and closeWrite in tunnel.go finds
// CloseWrite by type assertion, so without it a wrapped connection would
// never half-close.
func (c *deadlineConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}

	return nil
}
