package outcap

import (
	"strings"
	"testing"
)

func TestBufferKeepsHeadAndTail(t *testing.T) {
	b := NewBuffer(100)
	in := strings.Repeat("A", 60) + strings.Repeat("B", 60) + strings.Repeat("C", 60)
	if _, err := b.Write([]byte(in)); err != nil {
		t.Fatal(err)
	}
	if b.Total() != len(in) {
		t.Fatalf("total = %d, want %d", b.Total(), len(in))
	}
	if !b.Truncated() {
		t.Fatal("expected truncation")
	}
	got := b.String()
	if !strings.HasPrefix(got, strings.Repeat("A", 50)) {
		t.Fatalf("missing head: %q", got[:80])
	}
	if !strings.HasSuffix(got, strings.Repeat("C", 50)) {
		t.Fatalf("missing tail: %q", got[len(got)-80:])
	}
	if !strings.Contains(got, "truncated 80 bytes") {
		t.Fatalf("missing marker: %q", got)
	}
}

func TestBufferExactLimitNotTruncated(t *testing.T) {
	b := NewBuffer(100)
	_, _ = b.Write([]byte(strings.Repeat("x", 100)))
	if b.Truncated() {
		t.Fatal("exactly-at-limit output must not be truncated")
	}
	if len(b.String()) != 100 {
		t.Fatalf("len = %d, want 100", len(b.String()))
	}
}

func TestClipPairBreaksBudget(t *testing.T) {
	out := strings.Repeat("o", 40*1024)
	errS := strings.Repeat("e", 8*1024)
	so, se, truncated, total := ClipPair(out, errS, DefaultLimit)
	if !truncated {
		t.Fatal("expected truncation")
	}
	if total != len(out)+len(errS) {
		t.Fatalf("total = %d", total)
	}
	if len(so) > 32*1024+80 {
		t.Fatalf("stdout kept too much: %d", len(so))
	}
	if se != errS {
		t.Fatalf("small stderr should be untouched")
	}
}
