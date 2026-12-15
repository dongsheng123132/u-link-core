package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/devicekey"
)

// StoredKey is the durable half of a device identity: only the bound public
// key is persisted. Pending enrollment codes and live websocket connections
// stay in memory because they are short-lived and bound to a connection.
type StoredKey struct {
	PublicKey string    `json:"public_key"`
	BoundAt   time.Time `json:"bound_at"`
}

type stateFile struct {
	Version    int                  `json:"version"`
	DeviceKeys map[string]StoredKey `json:"device_keys"`
}

// KeyStore atomically persists the relay's device-key registry to a JSON
// file (0600, write temp + fsync + rename). It has no third-party deps and
// works on all platforms the relay supports.
type KeyStore struct {
	path string
	mu   sync.Mutex
}

// NewKeyStore validates the path and makes sure its parent directory exists.
func NewKeyStore(path string) (*KeyStore, error) {
	if path == "" {
		return nil, fmt.Errorf("state file path is required")
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create state dir: %w", err)
		}
	}
	return &KeyStore{path: path}, nil
}

// Path returns the backing file path.
func (s *KeyStore) Path() string { return s.path }

func (s *KeyStore) load() (map[string]StoredKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]StoredKey{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state file %s: %w", s.path, err)
	}
	var st stateFile
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse state file %s: %w", s.path, err)
	}
	if st.Version != 0 && st.Version != 1 {
		return nil, fmt.Errorf("state file %s: unsupported version %d", s.path, st.Version)
	}
	if st.DeviceKeys == nil {
		st.DeviceKeys = map[string]StoredKey{}
	}
	for id, rec := range st.DeviceKeys {
		if id == "" || rec.PublicKey == "" {
			return nil, fmt.Errorf("state file %s: empty device id or public key", s.path)
		}
		if _, err := devicekey.DecodePublic(rec.PublicKey); err != nil {
			return nil, fmt.Errorf("state file %s: device %q has invalid public key: %w", s.path, id, err)
		}
	}
	return st.DeviceKeys, nil
}

func (s *KeyStore) save(keys map[string]StoredKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.MarshalIndent(stateFile{Version: 1, DeviceKeys: keys}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(s.path)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, ".ulink-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace state file: %w", err)
	}
	cleanup = false
	_ = os.Chmod(s.path, 0o600)
	return nil
}
