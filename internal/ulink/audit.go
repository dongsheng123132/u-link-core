package ulink

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/redact"
)

// AuditEntry is one line in the local audit log.  Every remote action is
// recorded so a human can reconstruct what an AI agent did across machines.
type AuditEntry struct {
	Time       time.Time `json:"ts"`
	Session    string    `json:"session"`
	Action     string    `json:"action"`
	Device     string    `json:"device,omitempty"`
	Command    string    `json:"command,omitempty"`
	ExitCode   int       `json:"exit_code,omitempty"`
	DurationMS int64     `json:"duration_ms,omitempty"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
}

// AppendAudit appends one entry to path as JSONL, creating 0700/0600 files.
// Command and Error are passed through the shared secret redactor first so
// command lines (and CLI errors) never leak credentials into the local log
// that AI tools can read back via `ulink_audit`.
func AppendAudit(path string, e AuditEntry) error {
	if path == "" {
		return nil
	}
	e.Command = redact.String(e.Command)
	e.Error = redact.String(e.Error)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewEncoder(f).Encode(e)
}

// maxAuditTail bounds a single audit read so an AI-supplied limit cannot
// allocate an unbounded in-memory slice.
const maxAuditTail = 1000

// auditTailChunk is how far ReadAuditTail steps backwards per read. Real
// usage logs can be ~1 GB with thousands of multi-KB command strings; reading
// from the end makes a tail read proportional to the requested tail rather
// than the whole history.
const (
	auditTailChunk       = 64 * 1024
	auditTailMaxBackscan = 64 * 1024 * 1024 // hard cap on bytes walked backwards
)

// ReadAuditTail returns the last n entries in file order. It walks backwards
// from EOF in bounded chunks, then parses/redacts only the selected lines.
// This keeps `ulink audit` / `ulink_audit` fast even when the local log has
// grown to hundreds of megabytes.
func ReadAuditTail(path string, n int) ([]AuditEntry, error) {
	if n <= 0 {
		n = 50
	}
	if n > maxAuditTail {
		n = maxAuditTail
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	if size == 0 {
		return nil, nil
	}

	pos := size
	newlines := 0
	backscan := 0
	var chunks [][]byte
	out := make([]AuditEntry, 0, n)
	needMore := false

	for {
		// Read backwards until we have seen n+1 newlines (one boundary plus
		// the requested entries), or until the backscan cap/file start.
		// A single command line can exceed auditTailChunk, so loop until
		// enough separators are found.
		for pos > 0 && backscan < auditTailMaxBackscan && (newlines < n+1 || needMore) {
			needMore = false
			readSize := int64(auditTailChunk)
			if pos < readSize {
				readSize = pos
			}
			if remaining := int64(auditTailMaxBackscan - backscan); readSize > remaining {
				readSize = remaining
			}
			pos -= readSize
			backscan += int(readSize)
			buf := make([]byte, readSize)
			rn, rerr := f.ReadAt(buf, pos)
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return nil, rerr
			}
			buf = buf[:rn]
			for _, b := range buf {
				if b == '\n' {
					newlines++
				}
			}
			chunks = append(chunks, buf)
		}

		total := 0
		for _, c := range chunks {
			total += len(c)
		}
		tail := make([]byte, 0, total)
		for i := len(chunks) - 1; i >= 0; i-- {
			tail = append(tail, chunks[i]...)
		}
		lines := bytes.Split(tail, []byte("\n"))
		startIdx := 0
		if pos > 0 && len(lines) > 0 {
			// The first element is probably a mid-line fragment; drop it.
			startIdx = 1
		}
		out = out[:0]
		for i := len(lines) - 1; i >= startIdx && len(out) < n; i-- {
			line := bytes.TrimSpace(lines[i])
			if len(line) == 0 {
				continue
			}
			var e AuditEntry
			if err := json.Unmarshal(line, &e); err != nil {
				continue
			}
			// Redact again on read so legacy lines written before v0.6 do not
			// leak secrets into an AI context through `ulink_audit`.
			e.Command = redact.String(e.Command)
			e.Error = redact.String(e.Error)
			out = append(out, e)
		}
		if len(out) >= n || pos == 0 || backscan >= auditTailMaxBackscan {
			break
		}
		// Trailing blank/corrupt lines consumed the newline budget but did
		// not yield enough valid entries: pull at least one more chunk.
		needMore = true
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}
