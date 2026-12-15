package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/protocol"
	"github.com/dongsheng123132/remote-agent/internal/wsconn"
	"github.com/gorilla/websocket"
)

func TestPendingTTLForMessage(t *testing.T) {
	cases := []struct {
		name string
		msg  protocol.Message
		want time.Duration
	}{
		{"exec default", protocol.Message{Type: protocol.TypeExec}, pendingTTL},
		{"exec short timeout keeps five-minute floor", protocol.Message{Type: protocol.TypeExec, TimeoutSec: 2}, pendingTTL},
		{"exec 600s extends beyond default", protocol.Message{Type: protocol.TypeExec, TimeoutSec: 600}, 660 * time.Second},
		{"exec timeout capped at one day plus grace", protocol.Message{Type: protocol.TypeExec, TimeoutSec: 1000000}, 86460 * time.Second},
		{"file pull keeps default", protocol.Message{Type: protocol.TypeFilePull}, pendingTTL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pendingTTLForMessage(tc.msg); got != tc.want {
				t.Fatalf("pendingTTLForMessage = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPendingFailureMessageTypes(t *testing.T) {
	cases := []struct {
		reqType string
		want    string
		check   func(protocol.Message) bool
	}{
		{protocol.TypeExec, protocol.TypeResult, func(m protocol.Message) bool { return m.ExitCode == -1 && m.Error != "" }},
		{protocol.TypeFilePull, protocol.TypeFilePullChunk, func(m protocol.Message) bool { return m.EOF && m.Error != "" }},
		{protocol.TypeFilePush, protocol.TypeFilePushAck, func(m protocol.Message) bool { return !m.Success && m.Error != "" }},
	}
	for _, tc := range cases {
		entry := &pendingEntry{deviceID: "dev-1", requestType: tc.reqType}
		msg := pendingFailureMessage(entry, "device offline")
		if msg.Type != tc.want || !tc.check(msg) {
			t.Fatalf("request %s -> unexpected failure frame: %+v", tc.reqType, msg)
		}
	}
}

// When the agent socket goes away while a request is in flight, the waiting
// controller must receive a terminal error immediately instead of hanging
// forever on heartbeat pongs.
func TestRemoveDeviceFailsPending(t *testing.T) {
	up := websocket.Upgrader{}
	rawCh := make(chan *websocket.Conn, 1)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		rawCh <- c
		<-done
		_ = c.Close()
	}))
	t.Cleanup(func() { close(done); srv.Close() })

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	clientRaw, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientRaw.Close() })
	serverRaw := <-rawCh
	conn := wsconn.New(serverRaw)

	hub := NewHub("agent", "controller")
	hub.RegisterDeviceWithKey("dev-1", "host", "linux", "test", "", conn)
	hub.RegisterPending("req-1", "dev-1", protocol.TypeExec, conn, 0)
	hub.RemoveDevice(conn)

	_ = clientRaw.SetReadDeadline(time.Now().Add(2 * time.Second))
	var msg protocol.Message
	if err := clientRaw.ReadJSON(&msg); err != nil {
		t.Fatalf("waiting controller got no terminal failure frame: %v", err)
	}
	if msg.Type != protocol.TypeResult || msg.RequestID != "req-1" || msg.Error == "" || msg.ExitCode != -1 {
		t.Fatalf("unexpected terminal failure frame: %+v", msg)
	}
	hub.pendingMu.RLock()
	_, stillPending := hub.pending["req-1"]
	hub.pendingMu.RUnlock()
	if stillPending {
		t.Fatal("pending entry should be removed after device disconnect")
	}
}
