package agent

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/dongsheng123132/remote-agent/internal/outcap"
)

const (
	defaultTimeout = 5 * time.Minute
	// processWaitDelay bounds how long Wait blocks after the context fires
	// when a killed child leaves grandchildren holding stdout/stderr pipes.
	processWaitDelay = 2 * time.Second
)

// ExecResult holds the result of a buffered (non-streaming) command execution.
type ExecResult struct {
	Stdout     string
	Stderr     string
	ExitCode   int
	Truncated  bool
	TotalBytes int
	TimedOut   bool
}

// ChunkKind labels which pipe a streaming chunk came from.
type ChunkKind int

const (
	ChunkStdout ChunkKind = iota
	ChunkStderr
)

// Chunk is one fragment of streaming output.
type Chunk struct {
	Kind ChunkKind
	Data []byte
}

// ErrCancelled is returned by RunStream when the supplied context is
// cancelled before the command exits.  Callers should map it onto
// protocol.ExitCodeCancelled when serializing back to the controller.
var ErrCancelled = errors.New("exec cancelled")

// Execute runs a shell command and returns the buffered result.
// Preserved for the legacy non-streaming TypeExec path.
func Execute(command string) ExecResult {
	return ExecuteWithShell(command, "")
}

// ExecuteWithShell is like Execute but allows the caller to pick the
// runner (powershell, cmd, sh).  Empty shell = platform default.
func ExecuteWithShell(command, shell string) ExecResult {
	return ExecuteWithOptions(command, shell, defaultTimeout, 0)
}

// ExecuteWithOptions is the v0.6 entry point used by the agent's buffered
// exec path. timeout <= 0 uses the legacy five-minute default. maxOutput <= 0
// applies a safety ceiling (outcap.HardLimit) for old clients; new clients
// send an explicit budget (64 KiB by default). Output is kept as head+tail and
// carries an explicit truncation marker + counters so AI callers know it was
// clipped. The full output is never buffered in memory.
func ExecuteWithOptions(command, shell string, timeout time.Duration, maxOutput int) ExecResult {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	limit := effectiveOutputLimit(maxOutput)
	perStream := outcap.PerStreamLimit(limit)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := buildCmdShell(ctx, command, shell)
	configureCommandTree(cmd)
	outBuf := outcap.NewBuffer(perStream)
	errBuf := outcap.NewBuffer(perStream)
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf

	err := cmd.Run()
	timedOut := ctx.Err() == context.DeadlineExceeded
	if timedOut {
		// Put the notice inside the bounded stderr so the controller/agent
		// both see why the command stopped and the limit still holds.
		_, _ = errBuf.Write([]byte("\ncommand timed out after " + timeout.String()))
	}
	exitCode := classifyExitErr(err, ctx)

	return ExecResult{
		Stdout:     outBuf.String(),
		Stderr:     errBuf.String(),
		ExitCode:   exitCode,
		Truncated:  outBuf.Truncated() || errBuf.Truncated(),
		TotalBytes: outBuf.Total() + errBuf.Total(),
		TimedOut:   timedOut,
	}
}

func effectiveOutputLimit(max int) int {
	if max <= 0 {
		return outcap.HardLimit
	}
	if max > outcap.HardLimit {
		return outcap.HardLimit
	}
	if max < 2 {
		return 2
	}
	return max
}

// RunStream starts a command and emits Chunks on the returned channel
// as data arrives on stdout/stderr.  When the channel closes, the exit
// code is delivered via the result channel.  ctx cancellation kills the
// process; the returned PID lets the caller cross-reference an external
// kill request.
//
// The shell parameter selects the runner; empty falls back to the
// platform default (powershell on Windows, sh on unix).
func RunStream(ctx context.Context, command, shell string) (
	pid int,
	chunks <-chan Chunk,
	result <-chan int,
	err error,
) {
	cmd := buildCmdShell(ctx, command, shell)
	configureCommandTree(cmd)

	stdoutPipe, perr := cmd.StdoutPipe()
	if perr != nil {
		return 0, nil, nil, perr
	}
	stderrPipe, perr := cmd.StderrPipe()
	if perr != nil {
		return 0, nil, nil, perr
	}

	if err := cmd.Start(); err != nil {
		return 0, nil, nil, err
	}

	chunkCh := make(chan Chunk, 32)
	resultCh := make(chan int, 1)

	var wg sync.WaitGroup
	wg.Add(2)
	go pumpPipe(stdoutPipe, ChunkStdout, chunkCh, &wg)
	go pumpPipe(stderrPipe, ChunkStderr, chunkCh, &wg)

	go func() {
		wg.Wait()
		close(chunkCh)

		err := cmd.Wait()
		exitCode := classifyExitErr(err, ctx)
		resultCh <- exitCode
		close(resultCh)
	}()

	return cmd.Process.Pid, chunkCh, resultCh, nil
}

// pumpPipe forwards a single pipe into the chunk channel until EOF.
func pumpPipe(r io.ReadCloser, kind ChunkKind, out chan<- Chunk, wg *sync.WaitGroup) {
	defer wg.Done()
	defer r.Close()
	buf := make([]byte, 16*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			cp := make([]byte, n)
			copy(cp, buf[:n])
			out <- Chunk{Kind: kind, Data: cp}
		}
		if err != nil {
			return
		}
	}
}

// classifyExitErr converts a context cancellation/deadline, a *exec.ExitError,
// or a nil err into a single int exit code. Context termination wins over the
// synthetic -1 from the killed process so callers can distinguish timeout.
func classifyExitErr(err error, ctx context.Context) int {
	if ctx != nil && (errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.Canceled)) {
		return -1
	}
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
