package ulink

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dongsheng123132/remote-agent/internal/protocol"
	"github.com/gorilla/websocket"
)

// startControllerWSServer mimics the relay's controller endpoint: it accepts
// one auth frame and then hands the socket to serve(idx, raw, conns).
func startControllerWSServer(t *testing.T, serve func(idx int64, raw *websocket.Conn, conns *atomic.Int64)) (string, *atomic.Int64) {
	t.Helper()
	var conns atomic.Int64
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer raw.Close()
		idx := conns.Add(1)
		var auth protocol.Message
		if err := raw.ReadJSON(&auth); err != nil || auth.Type != protocol.TypeAuth {
			return
		}
		_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeAuthResult, Success: true})
		serve(idx, raw, &conns)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http"), &conns
}

func newMCPTestServer(t *testing.T, relay string) *MCPServer {
	t.Helper()
	return &MCPServer{Cfg: &Config{
		Relay: relay, ControllerToken: "test-controller-token",
		AuditPath: filepath.Join(t.TempDir(), "audit.jsonl"),
	}}
}

func runMCPInput(t *testing.T, srv *MCPServer, input string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	srv.Out = &out
	if err := srv.Serve(strings.NewReader(input)); err != nil {
		t.Fatalf("mcp serve: %v", err)
	}
	var responses []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad MCP JSON line %q: %v", line, err)
		}
		responses = append(responses, m)
	}
	return responses
}

func resultText(resp map[string]any) string {
	res, _ := resp["result"].(map[string]any)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	return text
}

func resultIsError(resp map[string]any) bool {
	res, _ := resp["result"].(map[string]any)
	e, _ := res["isError"].(bool)
	return e
}

func TestMCPReusesSingleControllerConnection(t *testing.T) {
	relay, conns := startControllerWSServer(t, func(idx int64, raw *websocket.Conn, conns *atomic.Int64) {
		for {
			var msg protocol.Message
			if err := raw.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Type {
			case protocol.TypeListDevices:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeDevices, Devices: []protocol.DeviceInfo{{ID: "dev-1", Hostname: "h", OS: "linux", Online: true}}})
			case protocol.TypeExec:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeResult, RequestID: msg.RequestID, DeviceID: "dev-1", Stdout: "ok\n", ExitCode: 0, TotalBytes: 3})
			case protocol.TypeHeartbeat:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypePong})
			}
		}
	})
	srv := newMCPTestServer(t, relay)
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ulink_devices","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ulink_run","arguments":{"device":"dev-1","command":"echo ok"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ulink_devices","arguments":{}}}`,
	}, "\n") + "\n"
	responses := runMCPInput(t, srv, input)
	if len(responses) != 5 {
		t.Fatalf("want 5 responses, got %d", len(responses))
	}
	if resultIsError(responses[2]) || !strings.Contains(resultText(responses[2]), "dev-1") {
		t.Fatalf("devices failed: %+v", responses[2])
	}
	if resultIsError(responses[3]) || !strings.Contains(resultText(responses[3]), "ok") {
		t.Fatalf("run failed: %+v", responses[3])
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("expected one reused controller connection, got %d", got)
	}
}

func TestMCPReadReconnectsOnceAfterStaleConnection(t *testing.T) {
	relay, conns := startControllerWSServer(t, func(idx int64, raw *websocket.Conn, conns *atomic.Int64) {
		for {
			var msg protocol.Message
			if err := raw.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Type {
			case protocol.TypeListDevices:
				if idx == 1 {
					// Simulate a stale first connection: die without replying.
					_ = raw.Close()
					return
				}
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeDevices, Devices: []protocol.DeviceInfo{{ID: "dev-after-retry", Hostname: "h", OS: "linux", Online: true}}})
			case protocol.TypeHeartbeat:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypePong})
			}
		}
	})
	srv := newMCPTestServer(t, relay)
	responses := runMCPInput(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ulink_devices","arguments":{}}}`+"\n")
	if len(responses) != 1 || resultIsError(responses[0]) {
		t.Fatalf("read retry failed: %+v", responses)
	}
	if !strings.Contains(resultText(responses[0]), "dev-after-retry") {
		t.Fatalf("unexpected devices text: %s", resultText(responses[0]))
	}
	if got := conns.Load(); got != 2 {
		t.Fatalf("expected exactly two connections (initial + one retry), got %d", got)
	}
}

func TestMCPDoesNotReplaySideEffectingRun(t *testing.T) {
	var execs atomic.Int64
	relay, conns := startControllerWSServer(t, func(idx int64, raw *websocket.Conn, conns *atomic.Int64) {
		for {
			var msg protocol.Message
			if err := raw.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Type {
			case protocol.TypeExec:
				execs.Add(1)
				// Drop the connection after receiving the command: the command
				// may already have run, so MCP must not auto-replay it.
				_ = raw.Close()
				return
			case protocol.TypeListDevices:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeDevices})
			case protocol.TypeHeartbeat:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypePong})
			}
		}
	})
	srv := newMCPTestServer(t, relay)
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ulink_run","arguments":{"device":"dev-1","command":"echo side-effect"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ulink_devices","arguments":{}}}` + "\n"
	responses := runMCPInput(t, srv, input)
	if len(responses) != 2 {
		t.Fatalf("want 2 responses, got %d", len(responses))
	}
	if !resultIsError(responses[0]) {
		t.Fatalf("expected run to fail after connection drop, got %+v", responses[0])
	}
	if got := execs.Load(); got != 1 {
		t.Fatalf("side-effect command was replayed: exec count=%d", got)
	}
	if got := conns.Load(); got != 2 {
		t.Fatalf("expected a fresh connection for the next call, got %d", got)
	}
	if resultIsError(responses[1]) {
		t.Fatalf("devices after broken run should succeed on a new connection: %+v", responses[1])
	}
}

func TestMCPUsageErrorDoesNotOpenOrCloseConnection(t *testing.T) {
	relay, conns := startControllerWSServer(t, func(idx int64, raw *websocket.Conn, conns *atomic.Int64) {
		for {
			var msg protocol.Message
			if err := raw.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == protocol.TypeListDevices {
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeDevices})
			}
			if msg.Type == protocol.TypeHeartbeat {
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypePong})
			}
		}
	})
	srv := newMCPTestServer(t, relay)
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ulink_run","arguments":{"device":"dev-1","command":""}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ulink_devices","arguments":{}}}` + "\n"
	responses := runMCPInput(t, srv, input)
	if len(responses) != 2 {
		t.Fatalf("want 2 responses, got %d", len(responses))
	}
	if !resultIsError(responses[0]) || !strings.Contains(resultText(responses[0]), "usage") {
		t.Fatalf("empty command should be a usage error: %+v", responses[0])
	}
	if resultIsError(responses[1]) {
		t.Fatalf("devices after usage error failed: %+v", responses[1])
	}
	if got := conns.Load(); got != 1 {
		t.Fatalf("usage error should not force extra connections, got %d", got)
	}
}

func TestMCPTypeAuditDoesNotLeakTextOrBase64(t *testing.T) {
	var sawExec atomic.Bool
	relay, _ := startControllerWSServer(t, func(idx int64, raw *websocket.Conn, conns *atomic.Int64) {
		for {
			var msg protocol.Message
			if err := raw.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Type {
			case protocol.TypeListDevices:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeDevices, Devices: []protocol.DeviceInfo{{ID: "dev-1", Hostname: "h", OS: "linux", Online: true}}})
			case protocol.TypeExec:
				sawExec.Store(true)
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypeResult, RequestID: msg.RequestID, DeviceID: "dev-1", ExitCode: 0})
			case protocol.TypeHeartbeat:
				_ = raw.WriteJSON(protocol.Message{Type: protocol.TypePong})
			}
		}
	})
	srv := newMCPTestServer(t, relay)
	secret := "TYPE_SECRET_VALUE_DO_NOT_LOG"
	argsJSON, _ := json.Marshal(map[string]any{"name": "ulink_type", "arguments": map[string]any{"device": "dev-1", "text": secret}})
	input := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":%s}`+"\n", argsJSON)
	responses := runMCPInput(t, srv, input)
	if len(responses) != 1 || resultIsError(responses[0]) {
		t.Fatalf("type failed: %+v", responses)
	}
	if !sawExec.Load() {
		t.Fatal("type did not reach the remote exec path")
	}
	audit, err := os.ReadFile(srv.Cfg.AuditPath)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(secret))
	for _, leak := range []string{secret, b64, "xclip", "pbcopy"} {
		if strings.Contains(string(audit), leak) {
			t.Fatalf("audit leaked %q: %s", leak, audit)
		}
	}
	if !strings.Contains(string(audit), `"action":"type"`) || !strings.Contains(string(audit), "type chars=") {
		t.Fatalf("type audit entry missing: %s", audit)
	}
}
