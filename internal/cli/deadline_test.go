package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/protocol"
	"github.com/gorilla/websocket"
)

// Even if the relay keeps answering heartbeats with pongs (so the per-read
// idle deadline never fires), ExecOpts must return a timeout error once the
// requested exec timeout + grace has elapsed.
func TestExecOptsHonorsOverallDeadlineDespiteHeartbeatPongs(t *testing.T) {
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer raw.Close()
		var auth protocol.Message
		if err := raw.ReadJSON(&auth); err != nil {
			return
		}
		_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeAuthResult, Success: true})
		var exec protocol.Message
		if err := raw.ReadJSON(&exec); err != nil || exec.Type != protocol.TypeExec {
			return
		}
		// Never answer the exec; keep the socket lively like a relay whose
		// pending entry was lost while the controller heartbeat continues.
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if err := raw.WriteJSON(protocol.Message{Type: protocol.TypePong}); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}))
	defer srv.Close()

	old := execResponseGrace
	execResponseGrace = 100 * time.Millisecond
	defer func() { execResponseGrace = old }()

	c := NewClient("ws"+strings.TrimPrefix(srv.URL, "http"), "test-token")
	c.SetBypassProxy(true)
	if err := c.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer c.Close()

	start := time.Now()
	_, err := c.ExecOpts("dev-1", "echo hi", ExecOptions{TimeoutSec: 1})
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "timeout") {
		t.Fatalf("error should mention timeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("ExecOpts ignored its overall deadline: took %v", elapsed)
	}
}
