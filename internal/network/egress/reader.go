package egress

import (
	"bufio"
	"io"
)

// newReader wraps a connection for request parsing. The buffer is small on
// purpose: CONNECT heads are tiny and the limits in request.go bound how
// much is ever read before a decision.
func newReader(r io.Reader) *bufio.Reader {
	return bufio.NewReaderSize(r, 4096)
}
