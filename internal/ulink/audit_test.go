package ulink

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAppendAndReadAuditTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")

	for i := 1; i <= 3; i++ {
		e := AuditEntry{
			Time:     time.Unix(int64(i), 0).UTC(),
			Session:  "s",
			Action:   "run",
			Device:   "dev",
			Command:  "cmd",
			ExitCode: i,
			OK:       i == 0,
		}
		if err := AppendAudit(path, e); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	entries, err := ReadAuditTail(path, 2)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(entries))
	}
	if entries[0].ExitCode != 2 || entries[1].ExitCode != 3 {
		t.Fatalf("want [2 3], got [%d %d]", entries[0].ExitCode, entries[1].ExitCode)
	}
}

func TestReadAuditTailMissingFile(t *testing.T) {
	entries, err := ReadAuditTail(filepath.Join(t.TempDir(), "missing.jsonl"), 5)
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("want empty, got %d", len(entries))
	}
}

func TestAppendAuditPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "audit.jsonl")
	if err := AppendAudit(path, AuditEntry{Action: "x"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		// Windows has no POSIX permission bits, so this check is Unix-only.
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("audit file is too open: %v", info.Mode().Perm())
		}
	}
}

func TestAppendAuditRedactsSecretsAndLegacyRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	secretCmd := `curl -H "Authorization: Bearer supertoken123" --password hunter2 --token abcdef api_key=xyz`
	if err := AppendAudit(path, AuditEntry{Action: "run", Command: secretCmd, Error: "password=hunter2"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"supertoken123", "hunter2", "abcdef", "xyz"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("audit file leaked %q: %s", leak, raw)
		}
	}
	// A legacy line written before redaction must also be redacted on read.
	legacy := `{"ts":"2026-01-01T00:00:00Z","session":"s","action":"run","device":"d","command":"echo token=legacysecret","ok":true}` + "\n"
	if err := os.WriteFile(path, append(raw, []byte(legacy)...), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadAuditTail(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(entries))
	}
	if strings.Contains(entries[1].Command, "legacysecret") {
		t.Fatalf("legacy audit line was not redacted on read: %q", entries[1].Command)
	}
}

func TestReadAuditTailHugeLinesAndChunkBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	// Five entries whose command is much larger than auditTailChunk, so a
	// naive tail read would land mid-line or hit an old scanner token limit.
	big := strings.Repeat("0123456789abcdef", 20000) // 320 KB
	for i := 1; i <= 5; i++ {
		e := AuditEntry{
			Time: time.Unix(int64(i), 0).UTC(), Session: "s", Action: "run",
			Device: "dev-" + string(rune('0'+i)), Command: big + "-" + string(rune('0'+i)), OK: true,
		}
		if err := AppendAudit(path, e); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := ReadAuditTail(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(entries))
	}
	if entries[0].Device != "dev-4" || entries[1].Device != "dev-5" {
		t.Fatalf("wrong tail entries: %q, %q", entries[0].Device, entries[1].Device)
	}
	if !strings.HasSuffix(entries[1].Command, "-5") || len(entries[1].Command) < len(big) {
		t.Fatalf("last command was not parsed intact (len=%d)", len(entries[1].Command))
	}
}

func TestReadAuditTailSkipsTrailingGarbageAndBlankLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	for i := 1; i <= 5; i++ {
		if err := AppendAudit(path, AuditEntry{Action: "run", Device: "dev-" + string(rune('0'+i)), OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	// Blanks + corrupt JSON after the last valid entries must not cause the
	// reader to return fewer than n valid entries.
	_, _ = f.WriteString("\n\nnot-json\n{\"broken\":\n\n\n")
	_ = f.Close()
	entries, err := ReadAuditTail(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("want 2 valid entries despite trailing garbage, got %d", len(entries))
	}
	if entries[0].Device != "dev-4" || entries[1].Device != "dev-5" {
		t.Fatalf("wrong entries: %q, %q", entries[0].Device, entries[1].Device)
	}
}
