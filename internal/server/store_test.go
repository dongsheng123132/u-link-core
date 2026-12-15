package server

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/devicekey"
	"github.com/dongsheng123132/remote-agent/internal/protocol"
)

func TestKeyStoreAtomicSaveAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "state.json")
	store, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := store.load()
	if err != nil || len(empty) != 0 {
		t.Fatalf("missing state should load empty: len=%d err=%v", len(empty), err)
	}
	_, pub, err := devicekey.LoadOrCreate(filepath.Join(t.TempDir(), "device.key"))
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := devicekey.PublicBase64(pub)
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.save(map[string]StoredKey{
		"pc-1": {PublicKey: pubB64, BoundAt: now},
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := store.load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded["pc-1"].PublicKey != pubB64 {
		t.Fatalf("public key did not round-trip: %+v", loaded)
	}
	if !loaded["pc-1"].BoundAt.Equal(now) {
		t.Fatalf("bound_at did not round-trip: %v != %v", loaded["pc-1"].BoundAt, now)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("state file mode = %o, want 600", info.Mode().Perm())
		}
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".ulink-state-*.tmp"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary state files left behind: %v", leftovers)
	}

	// Corrupt state must fail closed instead of silently starting with no keys.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.load(); err == nil {
		t.Fatal("corrupt state file should return an error")
	}
}

func TestKeyStoreRejectsInvalidPublicKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"device_keys":{"pc-1":{"public_key":"not-a-key"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.load(); err == nil || !strings.Contains(err.Error(), "invalid public key") {
		t.Fatalf("want invalid public key error, got %v", err)
	}
}

func registerNewDeviceForStoreTest(t *testing.T, hub *Hub, url string, priv []byte, pubB64 string) {
	t.Helper()
	code, _ := hub.IssuePairCode()
	raw := dialAgent(t, url)
	if err := raw.WriteJSON(protocol.Message{
		Type: protocol.TypeRegister, DeviceID: "pc-persist", Hostname: "host",
		OS: "linux", Version: "test", PublicKey: pubB64, PairingCode: code,
	}); err != nil {
		t.Fatal(err)
	}
	challenge := readType(t, raw, protocol.TypeRegisterChallenge)
	var privKey = priv
	sig := devicekey.SignMessage(privKey, devicekey.RegisterMessage("pc-persist", challenge.Nonce))
	if err := raw.WriteJSON(protocol.Message{
		Type: protocol.TypeRegisterProof, DeviceID: "pc-persist",
		PublicKey: pubB64, Nonce: challenge.Nonce, Signature: sig,
	}); err != nil {
		t.Fatal(err)
	}
	if got := readType(t, raw, protocol.TypeRegisterResult); !got.Success {
		t.Fatalf("registration failed: %s", got.Error)
	}
	_ = raw.Close()
}

func proveKnownDeviceForStoreTest(t *testing.T, url string, priv []byte, pubB64 string) protocol.Message {
	t.Helper()
	raw := dialAgent(t, url)
	if err := raw.WriteJSON(protocol.Message{
		Type: protocol.TypeRegister, DeviceID: "pc-persist", Hostname: "host",
		OS: "linux", Version: "test", PublicKey: pubB64,
	}); err != nil {
		t.Fatal(err)
	}
	challenge := readType(t, raw, protocol.TypeRegisterChallenge)
	sig := devicekey.SignMessage(priv, devicekey.RegisterMessage("pc-persist", challenge.Nonce))
	if err := raw.WriteJSON(protocol.Message{
		Type: protocol.TypeRegisterProof, DeviceID: "pc-persist",
		PublicKey: pubB64, Nonce: challenge.Nonce, Signature: sig,
	}); err != nil {
		t.Fatal(err)
	}
	return readType(t, raw, protocol.TypeRegisterResult)
}

// The core restart guarantee: after a relay restart with the same state file,
// an already-bound device re-authenticates with its Ed25519 key and needs no
// new pairing code. Revocation is durable too.
func TestHubRestartPreservesDeviceKeysWithoutReEnroll(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	priv, pub, err := devicekey.LoadOrCreate(filepath.Join(t.TempDir(), "device.key"))
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := devicekey.PublicBase64(pub)

	store1, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	hub1 := NewHub("agent", "controller")
	hub1.SetRequireDeviceKeys(true)
	if err := hub1.AttachStore(store1); err != nil {
		t.Fatal(err)
	}
	url1 := startAgentServer(t, hub1)
	registerNewDeviceForStoreTest(t, hub1, url1, priv, pubB64)

	// Simulated relay restart: new hub, same state file.
	store2, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	hub2 := NewHub("agent", "controller")
	hub2.SetRequireDeviceKeys(true)
	if err := hub2.AttachStore(store2); err != nil {
		t.Fatal(err)
	}
	if _, ok := hub2.DeviceKey("pc-persist"); !ok {
		t.Fatal("device key was not loaded from state file")
	}
	url2 := startAgentServer(t, hub2)
	if got := proveKnownDeviceForStoreTest(t, url2, priv, pubB64); !got.Success {
		t.Fatalf("known device should reconnect without a pairing code, got: %s", got.Error)
	}

	// Revocation must be persisted: a third hub must not resurrect the key.
	ok, err := hub2.RevokeDeviceWithError("pc-persist")
	if err != nil || !ok {
		t.Fatalf("revoke: ok=%v err=%v", ok, err)
	}
	store3, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	hub3 := NewHub("agent", "controller")
	hub3.SetRequireDeviceKeys(true)
	if err := hub3.AttachStore(store3); err != nil {
		t.Fatal(err)
	}
	if _, exists := hub3.DeviceKey("pc-persist"); exists {
		t.Fatal("revoked key came back after reload")
	}
	url3 := startAgentServer(t, hub3)
	raw := dialAgent(t, url3)
	if got := register(t, raw, "pc-persist", pubB64, ""); got.Success {
		t.Fatal("revoked device must not register without a fresh pairing code")
	}
}

// A reconnect challenge is not an authorization to resurrect a key that was
// revoked while the proof was in flight.
func TestRevokeDuringReconnectChallengeCannotRebind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	priv, pub, err := devicekey.LoadOrCreate(filepath.Join(t.TempDir(), "device.key"))
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := devicekey.PublicBase64(pub)

	store, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub("agent", "controller")
	hub.SetRequireDeviceKeys(true)
	if err := hub.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	url := startAgentServer(t, hub)
	registerNewDeviceForStoreTest(t, hub, url, priv, pubB64)

	// Start a reconnect: register (no code) → receive challenge.
	raw := dialAgent(t, url)
	if err := raw.WriteJSON(protocol.Message{
		Type: protocol.TypeRegister, DeviceID: "pc-persist", Hostname: "host",
		OS: "linux", Version: "test", PublicKey: pubB64,
	}); err != nil {
		t.Fatal(err)
	}
	challenge := readType(t, raw, protocol.TypeRegisterChallenge)

	// Operator revokes after the challenge was issued but before proof arrives.
	if ok, err := hub.RevokeDeviceWithError("pc-persist"); err != nil || !ok {
		t.Fatalf("revoke: ok=%v err=%v", ok, err)
	}

	sig := devicekey.SignMessage(priv, devicekey.RegisterMessage("pc-persist", challenge.Nonce))
	if err := raw.WriteJSON(protocol.Message{
		Type: protocol.TypeRegisterProof, DeviceID: "pc-persist",
		PublicKey: pubB64, Nonce: challenge.Nonce, Signature: sig,
	}); err != nil {
		t.Fatal(err)
	}
	if got := readType(t, raw, protocol.TypeRegisterResult); got.Success {
		t.Fatal("revoked device was re-bound by an in-flight reconnect proof")
	}
	if _, ok := hub.DeviceKey("pc-persist"); ok {
		t.Fatal("revoked key is present in memory after proof")
	}
	store2, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store2.load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded["pc-persist"]; ok {
		t.Fatal("revoked key was written back to state.json")
	}
}
