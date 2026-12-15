package ulink

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/cli"
	"github.com/dongsheng123132/remote-agent/internal/protocol"
)

// ScreenResult describes a captured remote frame.
type ScreenResult struct {
	Device     string `json:"device"`
	OS         string `json:"os"`
	RemotePath string `json:"remote_path"`
	LocalPath  string `json:"local_path"`
	Bytes      int64  `json:"bytes"`
}

// DeviceOS looks up the operating system of a device through the relay.
func DeviceOS(cfg *Config, device string) (string, error) {
	c, err := Connect(cfg)
	if err != nil {
		return "", err
	}
	defer c.Close()
	devices, err := c.ListDevices()
	if err != nil {
		return "", ClassifyError(err)
	}
	return deviceOSFromList(devices, device)
}

func deviceOSFromList(devices []protocol.DeviceInfo, device string) (string, error) {
	for _, d := range devices {
		if d.ID == device {
			return d.OS, nil
		}
	}
	return "", &Err{Code: "device_not_found", Message: "device not found: " + device, Hint: "run `ulink devices`"}
}

func newScreenHint() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("ulink-screen-%d-%s.png", time.Now().UnixNano(), hex.EncodeToString(b[:]))
}

func screenCaptureCommand(osName, remoteHint string) (command, shell string) {
	switch osName {
	case "darwin":
		return fmt.Sprintf(`p="$HOME/%s"; screencapture -x -t png "$p" 2>&1; echo "$p"`, remoteHint), ""
	case "windows":
		ps := fmt.Sprintf(`$p = Join-Path $env:TEMP '%s'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$b = [System.Windows.Forms.SystemInformation]::VirtualScreen
$bmp = New-Object System.Drawing.Bitmap $b.Width, $b.Height
$g = [System.Drawing.Graphics]::FromImage($bmp)
$g.CopyFromScreen($b.Location, [System.Drawing.Point]::Empty, $b.Size)
$bmp.Save($p, [System.Drawing.Imaging.ImageFormat]::Png)
$g.Dispose(); $bmp.Dispose()
Write-Output $p`, remoteHint)
		return ps, "powershell"
	default: // linux
		return fmt.Sprintf(`p="$HOME/%s"; import -window root "$p" 2>/dev/null || gnome-screenshot -f "$p" 2>/dev/null || scrot "$p" 2>/dev/null; echo "$p"`, remoteHint), ""
	}
}

// CaptureScreen grabs one frame from a device and downloads it. It uses one
// controller connection for all four steps (list devices → capture → pull →
// cleanup) instead of four separate WSS connections.
func CaptureScreen(cfg *Config, device, localPath string) (*ScreenResult, error) {
	c, err := Connect(cfg)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return captureScreenWithClient(c, cfg, NewSessionID(), device, localPath)
}

func captureScreenWithClient(c *cli.Client, cfg *Config, session, device, localPath string) (res *ScreenResult, err error) {
	start := time.Now()
	defer func() {
		entry := AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "screenshot",
			Device: device, Command: "screenshot", OK: err == nil,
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
	devices, err := c.ListDevices()
	if err != nil {
		return nil, ClassifyError(err)
	}
	osName, err := deviceOSFromList(devices, device)
	if err != nil {
		return nil, err
	}

	remoteHint := newScreenHint()
	command, shell := screenCaptureCommand(osName, remoteHint)
	msg, err := c.ExecOpts(device, command, cli.ExecOptions{Shell: shell, TimeoutSec: 60, MaxOutputBytes: DefaultMaxOutputBytes})
	if err != nil {
		return nil, ClassifyError(err)
	}
	remotePath := strings.Trim(lastLine(msg.Stdout), `"' `)
	if remotePath == "" {
		hint := strings.TrimSpace(msg.Stderr)
		if hint == "" {
			hint = fmt.Sprintf("capture exited with code %d", msg.ExitCode)
		}
		return nil, &Err{Code: "capture_failed", Message: "remote capture failed", Hint: hint}
	}
	if !isSafeCleanupPath(remotePath, remoteHint) {
		return nil, &Err{
			Code:    "capture_failed",
			Message: "remote capture returned an unexpected path",
			Hint:    "refusing to pull an unverified path; check the agent's screen-capture permissions",
		}
	}

	if localPath == "" {
		localPath = fmt.Sprintf("ulink-screen-%s-%d.png", device, time.Now().Unix())
	}
	if dir := filepath.Dir(localPath); dir != "" && dir != "." {
		_ = mkdirAll(dir)
	}

	n, pullErr := c.PullFile(device, remotePath, localPath)
	cleanupScreenWithClient(c, device, remotePath, remoteHint, osName)
	if pullErr != nil {
		return nil, ClassifyError(pullErr)
	}

	return &ScreenResult{
		Device:     device,
		OS:         osName,
		RemotePath: remotePath,
		LocalPath:  localPath,
		Bytes:      n,
	}, nil
}

// TypeText pastes text into the focused window of a remote device.
//
// The text is delivered through the clipboard (base64-encoded, so no quoting
// hazards) and pasted with the platform's standard paste shortcut.  macOS
// needs the agent to hold the Accessibility permission; Windows needs the
// interactive session; Linux needs xclip/xdotool.
//
// Only one audit line is written: action=type, command="type chars=N". The
// text itself is never written to local logs.
func TypeText(cfg *Config, device, text string) error {
	c, err := Connect(cfg)
	if err != nil {
		return err
	}
	defer c.Close()
	return typeTextWithClient(c, cfg, NewSessionID(), device, text)
}

func typeTextWithClient(c *cli.Client, cfg *Config, session, device, text string) (err error) {
	start := time.Now()
	defer func() {
		entry := AuditEntry{
			Time: time.Now().UTC(), Session: session, Action: "type",
			Device: device, Command: fmt.Sprintf("type chars=%d", len(text)), OK: err == nil,
			DurationMS: time.Since(start).Milliseconds(),
		}
		if err != nil {
			entry.Error = err.Error()
		}
		_ = AppendAudit(cfg.AuditPath, entry)
	}()

	if device == "" {
		return &Err{Code: "usage", Message: "device is required", Hint: "run `ulink devices`"}
	}
	if strings.TrimSpace(text) == "" {
		return &Err{Code: "usage", Message: "text is required", Hint: "usage: ulink type <device> --text \"...\""}
	}
	devices, listErr := c.ListDevices()
	if listErr != nil {
		return ClassifyError(listErr)
	}
	osName, err := deviceOSFromList(devices, device)
	if err != nil {
		return err
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(text))

	var command, shell string
	switch osName {
	case "darwin":
		command = fmt.Sprintf("printf %%s %s | base64 -D | pbcopy; osascript -e 'tell application \"System Events\" to keystroke \"v\" using command down'", b64)
	case "windows":
		shell = "powershell"
		command = fmt.Sprintf(`$t = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s'))
Set-Clipboard -Value $t
Start-Sleep -Milliseconds 250
(New-Object -ComObject WScript.Shell).SendKeys('^v')`, b64)
	default:
		command = fmt.Sprintf("(printf %%s %s | base64 -d | xclip -selection clipboard 2>/dev/null || printf %%s %s | base64 -d | xsel --clipboard 2>/dev/null); xdotool key ctrl+v 2>/dev/null || xdotool type %s",
			b64, b64, b64)
	}
	msg, execErr := c.ExecOpts(device, command, cli.ExecOptions{Shell: shell, TimeoutSec: 60, MaxOutputBytes: DefaultMaxOutputBytes})
	if execErr != nil {
		return ClassifyError(execErr)
	}
	if msg.ExitCode != 0 {
		hint := strings.TrimSpace(msg.Stderr)
		return &Err{Code: "remote_failed", Message: fmt.Sprintf("type command exited with code %d", msg.ExitCode), Hint: hint}
	}
	return nil
}

// isSafeCleanupPath accepts only the temp file this invocation planned:
// it must end in the generated hint and contain no shell metacharacters.
func isSafeCleanupPath(remotePath, remoteHint string) bool {
	if remotePath == "" || remoteHint == "" {
		return false
	}
	if !strings.HasSuffix(remotePath, remoteHint) {
		return false
	}
	for _, r := range remotePath {
		if r < 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '\'', '"', '`', '$', ';', '&', '|', '<', '>', '(', ')', '\n', '\r':
			return false
		}
	}
	return true
}

func shellQuoteUnix(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func quotePowerShell(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func cleanupScreenWithClient(c *cli.Client, device, remotePath, remoteHint, osName string) {
	if !isSafeCleanupPath(remotePath, remoteHint) {
		return
	}
	var command, shell string
	switch osName {
	case "windows":
		shell = "powershell"
		command = "Remove-Item -LiteralPath " + quotePowerShell(remotePath) + " -ErrorAction SilentlyContinue"
	default:
		command = "rm -f -- " + shellQuoteUnix(remotePath)
	}
	// Best-effort cleanup; never let it mask the capture result.
	_, _ = c.ExecOpts(device, command, cli.ExecOptions{Shell: shell, TimeoutSec: 20, MaxOutputBytes: 4096})
}

func lastLine(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if v := strings.TrimSpace(lines[i]); v != "" {
			return v
		}
	}
	return ""
}
