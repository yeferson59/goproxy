package main

import (
	"io"
	"math"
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

func NewHeaderLimiter(r io.Reader) *headerLimiter {
	return &headerLimiter{r: r}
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
