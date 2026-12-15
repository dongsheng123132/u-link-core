// Package outcap bounds command output before it reaches an AI context.
//
// The controller and agent both use the same head+tail policy so a truncated
// result looks the same whether the peer is old or new: keep at most limit
// bytes per result (split evenly between stdout and stderr), preserving the
// beginning and the end of each stream.
package outcap

import "fmt"

const (
	// DefaultLimit is the default output budget used by the AI-facing CLI/MCP
	// commands. It is split between stdout and stderr (32 KiB each).
	DefaultLimit = 64 * 1024
	// HardLimit is a safety ceiling for peers that do not send an explicit
	// MaxOutputBytes (old controllers): the agent still never buffers more
	// than this much per stream.
	HardLimit = 8 * 1024 * 1024
)

func marker(omitted int) string {
	return fmt.Sprintf("\n...[ulink: truncated %d bytes]...\n", omitted)
}

// Buffer is a bounded io.Writer that retains the head and tail of a stream.
type Buffer struct {
	limit   int
	headCap int
	tailCap int
	head    []byte
	tail    []byte
	total   int
}

// NewBuffer returns a buffer that retains at most limit bytes. The first half
// is kept from the beginning and the second half from the end.
func NewBuffer(limit int) *Buffer {
	if limit <= 0 {
		limit = HardLimit
	}
	if limit < 2 {
		limit = 2
	}
	headCap := limit / 2
	return &Buffer{limit: limit, headCap: headCap, tailCap: limit - headCap}
}

// Write implements io.Writer. It always reports the full input as written so
// the child process is never blocked by the cap.
func (b *Buffer) Write(p []byte) (int, error) {
	n := len(p)
	b.total += n
	if len(b.head) < b.headCap {
		take := b.headCap - len(b.head)
		if take > len(p) {
			take = len(p)
		}
		b.head = append(b.head, p[:take]...)
		p = p[take:]
	}
	if len(p) > 0 {
		b.tail = append(b.tail, p...)
		if len(b.tail) > b.tailCap {
			b.tail = b.tail[len(b.tail)-b.tailCap:]
		}
	}
	return n, nil
}

// Total reports the total number of bytes written, including discarded ones.
func (b *Buffer) Total() int { return b.total }

// Truncated reports whether bytes were discarded.
func (b *Buffer) Truncated() bool { return b.total > b.limit }

// String returns the retained content with an explicit omission marker when
// anything was discarded.
func (b *Buffer) String() string {
	if !b.Truncated() {
		return string(b.head) + string(b.tail)
	}
	omitted := b.total - len(b.head) - len(b.tail)
	return string(b.head) + marker(omitted) + string(b.tail)
}

// PerStreamLimit splits a total budget across stdout and stderr.
func PerStreamLimit(max int) int {
	if max <= 0 {
		max = DefaultLimit
	}
	if max < 2 {
		max = 2
	}
	return max / 2
}

// ClipPair applies the same head+tail policy to two already-captured strings.
// It is the client-side fallback for old agents that ignore MaxOutputBytes.
func ClipPair(stdout, stderr string, max int) (so, se string, truncated bool, total int) {
	if max <= 0 {
		max = DefaultLimit
	}
	if max < 2 {
		max = 2
	}
	outBudget := max / 2
	errBudget := max - outBudget
	so = clipString(stdout, outBudget)
	se = clipString(stderr, errBudget)
	total = len(stdout) + len(stderr)
	truncated = len(stdout) > outBudget || len(stderr) > errBudget
	return
}

func clipString(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	head := limit / 2
	tail := limit - head
	return s[:head] + marker(len(s)-limit) + s[len(s)-tail:]
}
