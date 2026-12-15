package ulink

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/cli"
	"github.com/dongsheng123132/remote-agent/internal/outcap"
	"github.com/dongsheng123132/remote-agent/internal/protocol"
)

// RelayURL normalises a relay base URL into the controller websocket URL.
func RelayURL(relay string) string {
	relay = strings.TrimSpace(relay)
	if strings.HasSuffix(relay, "/ws/controller") {
		return relay
	}
	return strings.TrimRight(relay, "/") + "/ws/controller"
}

// Connect dials the relay as a controller.
func Connect(cfg *Config) (*cli.Client, error) {
	if err := cfg.EnsureConnectedConfig(); err != nil {
		return nil, &Err{Code: "usage", Message: err.Error(), Hint: "run `ulink doctor` for a config check"}
	}
	c := cli.NewClient(RelayURL(cfg.Relay), cfg.ControllerToken)
	c.SetBypassProxy(true)
	if cfg.TLSPin != "" {
		c.SetTLSPin(cfg.TLSPin)
	} // the tool is used on Chinese laptops with Clash/TUN; do not route wss via HTTP_PROXY
	if err := c.Connect(); err != nil {
		return nil, ClassifyError(err)
	}
	return c, nil
}

// NewSessionID returns a short random id used in audit lines so one AI
// task can be correlated across several commands.
func NewSessionID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Run defaults used by the AI-facing CLI and MCP. They are deliberately
// tighter than the legacy agent default: an AI loop should fail fast and
// must never dump hundreds of kilobytes into its context.
const (
	DefaultRunTimeoutSec  = 120
	DefaultMaxOutputBytes = outcap.DefaultLimit
)

// RunOptions controls one AI-facing exec.
type RunOptions struct {
	Shell          string
	TimeoutSec     int
	MaxOutputBytes int
}

func normalizeRunOptions(opts RunOptions) RunOptions {
	if opts.TimeoutSec <= 0 {
		opts.TimeoutSec = DefaultRunTimeoutSec
	}
	if opts.TimeoutSec > 86400 {
		opts.TimeoutSec = 86400
	}
	if opts.MaxOutputBytes <= 0 {
		opts.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if opts.MaxOutputBytes > outcap.HardLimit {
		opts.MaxOutputBytes = outcap.HardLimit
	}
	if opts.MaxOutputBytes < 2 {
		opts.MaxOutputBytes = 2
	}
	return opts
}

// RunResult is the machine-readable outcome of one remote command.
type RunResult struct {
	Session    string `json:"session"`
	Device     string `json:"device"`
	Command    string `json:"command"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Truncated  bool   `json:"truncated,omitempty"`
	TotalBytes int    `json:"total_bytes,omitempty"`
}

// Run executes one command with the AI-facing defaults and records an audit
// line. It is kept for callers that only have the legacy (cfg, shell) shape.
func Run(cfg *Config, session, device, command, shell string) (*RunResult, error) {
	return RunWithOptions(cfg, session, device, command, RunOptions{Shell: shell})
}

// RunWithOptions is the configurable AI-facing exec: bounded output (64 KiB
// default) and a 120s default timeout. The timeout/output cap are sent as
// optional protocol fields, so old agents still work (client applies the
// output fallback locally; old agents keep their own timeout).
func RunWithOptions(cfg *Config, session, device, command string, opts RunOptions) (*RunResult, error) {
	if device == "" {
		return nil, &Err{Code: "usage", Message: "device is required", Hint: "run `ulink devices`"}
	}
	if command == "" {
		return nil, &Err{Code: "usage", Message: "command is required", Hint: "usage: ulink run <device> -- <command>"}
	}
	if session == "" {
		session = NewSessionID()
	}
	opts = normalizeRunOptions(opts)

	start := time.Now()
	c, err := Connect(cfg)
	if err != nil {
		_ = AppendAudit(cfg.AuditPath, AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "run",
			Device: device, Command: command, OK: false, Error: err.Error(),
			DurationMS: time.Since(start).Milliseconds(),
		})
		return nil, err
	}
	defer c.Close()

	res, err := runOnClient(c, session, device, command, opts)
	duration := time.Since(start).Milliseconds()
	if res != nil {
		res.DurationMS = duration
	}
	if err != nil {
		e := ClassifyError(err)
		_ = AppendAudit(cfg.AuditPath, AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "run",
			Device: device, Command: command, OK: false, Error: e.Message,
			DurationMS: duration,
		})
		return nil, e
	}
	_ = AppendAudit(cfg.AuditPath, AuditEntry{
		Time: time.Now().UTC(), Session: session, Action: "run",
		Device: device, Command: command, ExitCode: res.ExitCode,
		DurationMS: duration, OK: res.ExitCode == 0,
	})
	return res, nil
}

// runOnClient executes one command over an already-connected controller
// client without writing an audit line. It is shared by the one-shot CLI path
// and MCPServer's persistent connection.
func runOnClient(c *cli.Client, session, device, command string, opts RunOptions) (*RunResult, error) {
	opts = normalizeRunOptions(opts)
	if device == "" {
		return nil, &Err{Code: "usage", Message: "device is required", Hint: "run `ulink devices`"}
	}
	if command == "" {
		return nil, &Err{Code: "usage", Message: "command is required", Hint: "usage: ulink run <device> -- <command>"}
	}
	start := time.Now()
	msg, err := c.ExecOpts(device, command, cli.ExecOptions{
		Shell:          opts.Shell,
		TimeoutSec:     opts.TimeoutSec,
		MaxOutputBytes: opts.MaxOutputBytes,
	})
	if err != nil {
		return nil, ClassifyError(err)
	}
	if msg.Error != "" {
		return nil, ClassifyError(fmt.Errorf("%s", msg.Error))
	}
	stdout, stderr := msg.Stdout, msg.Stderr
	truncated, total := msg.Truncated, msg.TotalBytes
	if !msg.Truncated && msg.TotalBytes == 0 {
		// Old agent (or empty output): apply the same cap locally.
		stdout, stderr, truncated, total = outcap.ClipPair(msg.Stdout, msg.Stderr, opts.MaxOutputBytes)
	}
	res := &RunResult{
		Session:    session,
		Device:     device,
		Command:    command,
		Stdout:     stdout,
		Stderr:     stderr,
		ExitCode:   msg.ExitCode,
		DurationMS: time.Since(start).Milliseconds(),
		Truncated:  truncated,
		TotalBytes: total,
	}
	if msg.TimedOut {
		return nil, &Err{
			Code:    "timeout",
			Message: fmt.Sprintf("remote command timed out after %ds", opts.TimeoutSec),
			Hint:    "raise timeout_sec for a genuinely long command, or check whether it is waiting for input",
		}
	}
	return res, nil
}

// ListDevices returns online relay devices.
func ListDevices(cfg *Config) ([]protocol.DeviceInfo, error) {
	c, err := Connect(cfg)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	devices, err := c.ListDevices()
	if err != nil {
		return nil, ClassifyError(err)
	}
	return devices, nil
}

// IssuePairCode asks the relay for a one-time enrollment code.
func IssuePairCode(cfg *Config) (string, time.Time, error) {
	c, err := Connect(cfg)
	if err != nil {
		return "", time.Time{}, err
	}
	defer c.Close()
	code, expires, err := c.IssuePairCode()
	if err != nil {
		return "", time.Time{}, ClassifyError(err)
	}
	return code, expires, nil
}

// ApproveEnrollment approves an employee-initiated enrollment code.
func ApproveEnrollment(cfg *Config, code string) (string, string, error) {
	if strings.TrimSpace(code) == "" {
		return "", "", &Err{Code: "usage", Message: "enrollment code is required", Hint: "ask the employee for the 6-digit code"}
	}
	c, err := Connect(cfg)
	if err != nil {
		return "", "", err
	}
	defer c.Close()
	device, fingerprint, err := c.ApproveEnrollment(strings.TrimSpace(code))
	if err != nil {
		return "", "", ClassifyError(err)
	}
	return device, fingerprint, nil
}

// RevokeDevice removes a device key on the relay and disconnects it.
func RevokeDevice(cfg *Config, device string) error {
	if device == "" {
		return &Err{Code: "usage", Message: "device is required", Hint: "run `ulink devices`"}
	}
	c, err := Connect(cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.RevokeDevice(device); err != nil {
		return ClassifyError(err)
	}
	return nil
}

// pullFile downloads one remote file through a fresh controller connection.
func pullFile(cfg *Config, device, remotePath, localPath string) (int64, error) {
	c, err := Connect(cfg)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return c.PullFile(device, remotePath, localPath)
}

// mkdirAll creates a directory for local output files.
func mkdirAll(dir string) error {
	return os.MkdirAll(dir, 0o755)
}

// PingRelay verifies the relay is reachable and the token is accepted.
func PingRelay(cfg *Config) error {
	c, err := Connect(cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.ListDevices()
	if err != nil {
		return fmt.Errorf("list devices: %w", err)
	}
	return nil
}
