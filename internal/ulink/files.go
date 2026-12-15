package ulink

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/cli"
	"github.com/dongsheng123132/remote-agent/internal/protocol"
)

// FileResult is the machine-readable outcome of a push or pull.
type FileResult struct {
	Session    string `json:"session"`
	Device     string `json:"device"`
	Action     string `json:"action"`
	LocalPath  string `json:"local_path,omitempty"`
	RemotePath string `json:"remote_path"`
	Bytes      int64  `json:"bytes"`
	DurationMS int64  `json:"duration_ms"`
}

// PushFile uploads one local file to a paired device. The agent enforces its
// --file-roots allowlist and MaxPushFileSize (32 MiB).
func PushFile(cfg *Config, session, device, localPath, remotePath string) (*FileResult, error) {
	c, err := Connect(cfg)
	if err != nil {
		_ = AppendAudit(cfg.AuditPath, AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "push", Device: device,
			Command: fmt.Sprintf("%s -> %s", localPath, remotePath), OK: false, Error: err.Error(),
		})
		return nil, err
	}
	defer c.Close()
	return PushFileWithClient(c, cfg, session, device, localPath, remotePath)
}

// PushFileWithClient is PushFile over an already-connected client.
func PushFileWithClient(c *cli.Client, cfg *Config, session, device, localPath, remotePath string) (res *FileResult, err error) {
	start := time.Now()
	defer func() {
		entry := AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "push", Device: device,
			Command: fmt.Sprintf("%s -> %s", localPath, remotePath), OK: err == nil,
			DurationMS: time.Since(start).Milliseconds(),
		}
		if err != nil {
			entry.Error = err.Error()
		}
		_ = AppendAudit(cfg.AuditPath, entry)
	}()

	if device == "" {
		return nil, &Err{Code: "usage", Message: "device is required", Hint: "run `ulink devices`"}
	}
	if localPath == "" || remotePath == "" {
		return nil, &Err{Code: "usage", Message: "local and remote paths are required", Hint: "usage: ulink push <device> <local-path> <remote-path>"}
	}
	st, statErr := os.Stat(localPath)
	if statErr != nil {
		return nil, &Err{Code: "usage", Message: "local file: " + statErr.Error(), Hint: "check the local path"}
	}
	if st.IsDir() {
		return nil, &Err{Code: "usage", Message: "push expects a regular file", Hint: "tar/zip a directory first (max 32 MiB)"}
	}
	if st.Size() > protocol.MaxPushFileSize {
		return nil, &Err{
			Code:    "usage",
			Message: fmt.Sprintf("file too large: %d bytes (max %d)", st.Size(), protocol.MaxPushFileSize),
			Hint:    "split or compress the file before pushing",
		}
	}

	msg, pushErr := c.PushFile(device, localPath, remotePath)
	if pushErr != nil {
		return nil, ClassifyError(pushErr)
	}
	if msg == nil || !msg.Success {
		hint := ""
		if msg != nil {
			hint = msg.Error
		}
		return nil, ClassifyError(fmt.Errorf("push failed: %s", hint))
	}
	return &FileResult{
		Session: session, Device: device, Action: "push",
		LocalPath: localPath, RemotePath: remotePath, Bytes: st.Size(),
		DurationMS: time.Since(start).Milliseconds(),
	}, nil
}

// PullFile downloads one remote file to localPath. The agent enforces its
// --file-roots allowlist; the controller streams chunks to disk.
func PullFile(cfg *Config, session, device, remotePath, localPath string) (*FileResult, error) {
	c, err := Connect(cfg)
	if err != nil {
		_ = AppendAudit(cfg.AuditPath, AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "pull", Device: device,
			Command: fmt.Sprintf("%s -> %s", remotePath, localPath), OK: false, Error: err.Error(),
		})
		return nil, err
	}
	defer c.Close()
	return PullFileWithClient(c, cfg, session, device, remotePath, localPath)
}

// PullFileWithClient is PullFile over an already-connected client.
func PullFileWithClient(c *cli.Client, cfg *Config, session, device, remotePath, localPath string) (res *FileResult, err error) {
	start := time.Now()
	defer func() {
		entry := AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "pull", Device: device,
			Command: fmt.Sprintf("%s -> %s", remotePath, localPath), OK: err == nil,
			DurationMS: time.Since(start).Milliseconds(),
		}
		if err != nil {
			entry.Error = err.Error()
		}
		_ = AppendAudit(cfg.AuditPath, entry)
	}()

	if device == "" {
		return nil, &Err{Code: "usage", Message: "device is required", Hint: "run `ulink devices`"}
	}
	if remotePath == "" || localPath == "" {
		return nil, &Err{Code: "usage", Message: "remote and local paths are required", Hint: "usage: ulink pull <device> <remote-path> <local-path>"}
	}
	if dir := filepath.Dir(localPath); dir != "" && dir != "." {
		if mkErr := mkdirAll(dir); mkErr != nil {
			return nil, &Err{Code: "usage", Message: "create local directory: " + mkErr.Error()}
		}
	}
	n, pullErr := c.PullFile(device, remotePath, localPath)
	if pullErr != nil {
		return nil, ClassifyError(pullErr)
	}
	return &FileResult{
		Session: session, Device: device, Action: "pull",
		LocalPath: localPath, RemotePath: remotePath, Bytes: n,
		DurationMS: time.Since(start).Milliseconds(),
	}, nil
}
