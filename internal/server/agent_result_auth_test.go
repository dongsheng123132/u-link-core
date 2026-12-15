package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/devicekey"
	"github.com/dongsheng123132/remote-agent/internal/protocol"
	"github.com/dongsheng123132/remote-agent/internal/wsconn"
	"github.com/gorilla/websocket"
)

func newControllerCapture(t *testing.T) (*wsconn.Conn, *websocket.Conn) {
	t.Helper()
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
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return wsconn.New(<-rawCh), client
}

func newAgentEndpoint(t *testing.T, hub *Hub) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/agent", NewHandler(hub).HandleAgent)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/agent"
}

func dialRawAgent(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	raw, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return raw
}

func expectNoControllerMessage(t *testing.T, ctrl *websocket.Conn) {
	t.Helper()
	_ = ctrl.SetReadDeadline(time.Now().Add(350 * time.Millisecond))
	var msg protocol.Message
	if err := ctrl.ReadJSON(&msg); err == nil {
		t.Fatalf("controller received an injected frame: %+v", msg)
	}
}

func TestAgentResultRequiresAuthentication(t *testing.T) {
	hub := NewHub("agent", "controller")
	ctrlConn, ctrl := newControllerCapture(t)
	hub.RegisterPending("req-1", "dev-1", protocol.TypeExec, ctrlConn, 0)

	raw := dialRawAgent(t, newAgentEndpoint(t, hub))
	// No TypeAuth at all: a directly injected result must never be forwarded.
	if err := raw.WriteJSON(protocol.Message{Type: protocol.TypeResult, RequestID: "req-1", DeviceID: "", ExitCode: 0, Stdout: "injected"}); err != nil {
		t.Fatal(err)
	}
	expectNoControllerMessage(t, ctrl)
}

func TestAgentResultRequiresRegistrationNotJustToken(t *testing.T) {
	hub := NewHub("agent", "controller")
	ctrlConn, ctrl := newControllerCapture(t)
	hub.RegisterPending("req-1", "dev-1", protocol.TypeExec, ctrlConn, 0)

	raw := dialRawAgent(t, newAgentEndpoint(t, hub))
	// Authenticated with the agent token, but never registered as a device.
	if err := raw.WriteJSON(protocol.Message{Type: protocol.TypeAuth, Token: "agent"}); err != nil {
		t.Fatal(err)
	}
	var authResp protocol.Message
	_ = raw.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := raw.ReadJSON(&authResp); err != nil || !authResp.Success {
		t.Fatalf("agent auth failed: %+v err=%v", authResp, err)
	}
	if err := raw.WriteJSON(protocol.Message{Type: protocol.TypeResult, RequestID: "req-1", DeviceID: "", ExitCode: 0, Stdout: "injected"}); err != nil {
		t.Fatal(err)
	}
	expectNoControllerMessage(t, ctrl)
}

func TestRegisteredAgentResultDeviceIDIsForcedToOwnIdentity(t *testing.T) {
	hub := NewHub("agent", "controller") // legacy immediate registration for this test
	ctrlConn, ctrl := newControllerCapture(t)

	raw := dialRawAgent(t, newAgentEndpoint(t, hub))
	_ = raw.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := raw.WriteJSON(protocol.Message{Type: protocol.TypeAuth, Token: "agent"}); err != nil {
		t.Fatal(err)
	}
	var authResp protocol.Message
	if err := raw.ReadJSON(&authResp); err != nil || !authResp.Success {
		t.Fatalf("auth: %+v err=%v", authResp, err)
	}
	if err := raw.WriteJSON(protocol.Message{Type: protocol.TypeRegister, DeviceID: "dev-1", Hostname: "h", OS: "linux"}); err != nil {
		t.Fatal(err)
	}
	var regResp protocol.Message
	if err := raw.ReadJSON(&regResp); err != nil || !regResp.Success {
		t.Fatalf("register: %+v err=%v", regResp, err)
	}

	// A registered agent may return a result, but cannot claim another
	// device_id. The handler overwrites DeviceID with the registered identity.
	hub.RegisterPending("req-1", "dev-1", protocol.TypeExec, ctrlConn, 0)
	if err := raw.WriteJSON(protocol.Message{Type: protocol.TypeResult, RequestID: "req-1", DeviceID: "", ExitCode: 0, Stdout: "legit"}); err != nil {
		t.Fatal(err)
	}
	_ = ctrl.SetReadDeadline(time.Now().Add(2 * time.Second))
	var got protocol.Message
	if err := ctrl.ReadJSON(&got); err != nil {
		t.Fatalf("controller did not receive valid result: %v", err)
	}
	if got.RequestID != "req-1" || got.DeviceID != "dev-1" || got.Stdout != "legit" {
		t.Fatalf("unexpected forwarded result: %+v", got)
	}

	hub.RegisterPending("req-2", "dev-1", protocol.TypeExec, ctrlConn, 0)
	if err := raw.WriteJSON(protocol.Message{Type: protocol.TypeResult, RequestID: "req-2", DeviceID: "other-device", ExitCode: 0, Stdout: "spoof"}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.ReadJSON(&got); err != nil {
		t.Fatalf("controller did not receive second result: %v", err)
	}
	if got.RequestID != "req-2" || got.DeviceID != "dev-1" {
		t.Fatalf("device_id was not forced to registered identity: %+v", got)
	}
}

// Pending enrollment must not confer result-frame identity. The same socket
// only becomes valid after Hub registers it via TypeEnrollApprove.
func TestPendingEnrollmentCannotInjectResultBeforeOrAfterApproval(t *testing.T) {
	hub := NewHub("agent", "controller")
	hub.SetRequireDeviceKeys(true)
	mux := http.NewServeMux()
	h := NewHandler(hub)
	mux.HandleFunc("/ws/agent", h.HandleAgent)
	mux.HandleFunc("/ws/controller", h.HandleController)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	_, pub, err := devicekey.LoadOrCreate(filepath.Join(t.TempDir(), "device.key"))
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := devicekey.PublicBase64(pub)

	ctrlRaw, _, err := websocket.DefaultDialer.Dial(wsBase+"/ws/controller", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ctrlRaw.Close() })
	if err := ctrlRaw.WriteJSON(protocol.Message{Type: protocol.TypeAuth, Token: "controller"}); err != nil {
		t.Fatal(err)
	}
	if got := readType(t, ctrlRaw, protocol.TypeAuthResult); !got.Success {
		t.Fatalf("controller auth failed: %s", got.Error)
	}

	agentRaw, _, err := websocket.DefaultDialer.Dial(wsBase+"/ws/agent", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentRaw.Close() })
	if err := agentRaw.WriteJSON(protocol.Message{Type: protocol.TypeAuth, Token: "agent"}); err != nil {
		t.Fatal(err)
	}
	if got := readType(t, agentRaw, protocol.TypeAuthResult); !got.Success {
		t.Fatalf("agent auth failed: %s", got.Error)
	}
	if err := agentRaw.WriteJSON(protocol.Message{
		Type: protocol.TypeRegister, DeviceID: "pc-new", Hostname: "h", OS: "linux", Version: "t",
		PublicKey: pubB64, RequestEnrollment: true,
	}); err != nil {
		t.Fatal(err)
	}
	code := readType(t, agentRaw, protocol.TypeEnrollCode).Code
	if code == "" {
		t.Fatal("no enrollment code")
	}

	// Before approval: injecting a result must be ignored.
	ctrlConn1, ctrlClient1 := newControllerCapture(t)
	hub.RegisterPending("req-before", "pc-new", protocol.TypeExec, ctrlConn1, 0)
	if err := agentRaw.WriteJSON(protocol.Message{
		Type: protocol.TypeResult, RequestID: "req-before", DeviceID: "", ExitCode: 0, Stdout: "injected-before-approval",
	}); err != nil {
		t.Fatal(err)
	}
	expectNoControllerMessage(t, ctrlClient1)

	// Approve the pending enrollment through the controller protocol.
	if err := ctrlRaw.WriteJSON(protocol.Message{Type: protocol.TypeEnrollApprove, Code: code}); err != nil {
		t.Fatal(err)
	}
	if got := readType(t, ctrlRaw, protocol.TypeEnrollResult); !got.Success {
		t.Fatalf("enrollment approval failed: %s", got.Error)
	}
	// The agent receives enroll_approved on the existing socket (no reconnect).
	_ = agentRaw.SetReadDeadline(time.Now().Add(2 * time.Second))
	if got := readType(t, agentRaw, protocol.TypeEnrollApproved); got.DeviceID != "pc-new" {
		t.Fatalf("unexpected approval frame: %+v", got)
	}

	// After approval, the same socket is a registered device and may send results.
	ctrlConn2, ctrlClient2 := newControllerCapture(t)
	hub.RegisterPending("req-after", "pc-new", protocol.TypeExec, ctrlConn2, 0)
	if err := agentRaw.WriteJSON(protocol.Message{
		Type: protocol.TypeResult, RequestID: "req-after", DeviceID: "", ExitCode: 0, Stdout: "after-approval",
	}); err != nil {
		t.Fatal(err)
	}
	_ = ctrlClient2.SetReadDeadline(time.Now().Add(2 * time.Second))
	var got protocol.Message
	if err := ctrlClient2.ReadJSON(&got); err != nil {
		t.Fatalf("approved device result was not forwarded: %v", err)
	}
	if got.RequestID != "req-after" || got.DeviceID != "pc-new" || got.Stdout != "after-approval" {
		t.Fatalf("unexpected result after approval: %+v", got)
	}
}
