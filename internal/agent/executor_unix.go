//go:build !windows

package agent

import (
	"context"
	"os/exec"
	"syscall"
)

// buildCmdShell builds an sh/bash invocation for unix-like systems.
// shell selects the runner: "" / "sh" → /bin/sh -c, "bash" → /bin/bash -c.
// Anything else is treated as a literal interpreter path taking -c.
func buildCmdShell(ctx context.Context, command, shell string) *exec.Cmd {
	switch shell {
	case "", "sh":
		return exec.CommandContext(ctx, "sh", "-c", command)
	case "bash":
		return exec.CommandContext(ctx, "bash", "-c", command)
	default:
		return exec.CommandContext(ctx, shell, "-c", command)
	}
}

// buildCmd is the legacy v1 entry point.  Routes to the platform default.
func buildCmd(ctx context.Context, command string) *exec.Cmd {
	return buildCmdShell(ctx, command, "")
}

// configureCommandTree puts the shell and every descendant into one process
// group and kills the whole group on context cancellation. Without this,
// CommandContext kills only the shell and a pipeline/build child can keep the
// stdout/stderr pipes open, blocking Wait until that child exits naturally.
func configureCommandTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = processWaitDelay
}
