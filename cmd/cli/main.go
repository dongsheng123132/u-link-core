package main

import (
	"bufio"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"text/tabwriter"

	"github.com/dongsheng123132/remote-agent/internal/cli"
	"github.com/dongsheng123132/remote-agent/internal/version"
	"github.com/spf13/cobra"
)

var (
	serverAddr string
	token      string
	tlsPin     string
)

func main() {
	rootCmd := &cobra.Command{
		Use:   "remote-agent",
		Short: "Remote headless ops CLI tool",
	}

	defaultServer := os.Getenv("REMOTE_AGENT_SERVER")
	if defaultServer == "" {
		defaultServer = "ws://localhost:8900"
	}
	rootCmd.PersistentFlags().StringVar(&serverAddr, "server", defaultServer, "relay server address (env: REMOTE_AGENT_SERVER)")
	rootCmd.PersistentFlags().StringVar(&token, "token", "", "controller auth token (env: REMOTE_AGENT_TOKEN)")
	rootCmd.PersistentFlags().StringVar(&tlsPin, "tls-pin", os.Getenv("ULINK_TLS_PIN"), "relay TLS cert SHA-256 fingerprint")

	rootCmd.AddCommand(listCmd(), execCmd(), shellCmd(), pushCmd(), pullCmd(), versionCmd(), watchCmd(), diagnoseCmd())

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func newClient() *cli.Client {
	// Prefer env var to avoid token in shell history / process list
	if token == "" {
		token = os.Getenv("REMOTE_AGENT_TOKEN")
	}
	if token == "" {
		fmt.Fprintln(os.Stderr, "Error: token required. Set REMOTE_AGENT_TOKEN env or use --token flag")
		os.Exit(1)
	}
	wsURL := fmt.Sprintf("%s/ws/controller", serverAddr)
	c := cli.NewClient(wsURL, token)
	if tlsPin != "" {
		c.SetTLSPin(tlsPin)
	}
	if err := c.Connect(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	return c
}

func versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the CLI build version",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println(version.Version)
		},
	}
}

func listCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List online devices",
		Run: func(cmd *cobra.Command, args []string) {
			c := newClient()
			defer c.Close()

			devices, err := c.ListDevices()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			if len(devices) == 0 {
				fmt.Println("No devices online.")
				return
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
			fmt.Fprintln(w, "ID\tHOSTNAME\tOS\tVERSION\tSTATUS")
			for _, d := range devices {
				status := "offline"
				if d.Online {
					status = "online"
				}
				ver := d.Version
				if ver == "" {
					ver = "-"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", d.ID, d.Hostname, d.OS, ver, status)
			}
			w.Flush()
		},
	}
}

func execCmd() *cobra.Command {
	var (
		shell  string
		stream bool
	)
	cmd := &cobra.Command{
		Use:   "exec <device-id> <command>",
		Short: "Execute command on remote device",
		Long: `Execute a command on a remote device.

By default the command runs in the device's default shell — cmd.exe on
Windows (preserving v1 behaviour for callers passing cmd syntax like
echo %VAR%, & chaining, > redirect), sh on Linux/macOS.

Use --shell powershell on Windows when cmd.exe is being intercepted by
360 / 腾讯电脑管家 / similar consumer security tools.  Symptoms:
"exit code 127" with no command output.  PowerShell starts ~300 ms
slower but is the only path that consistently works on locked-down
home machines.

Use --stream to receive output incrementally as it arrives, rather
than waiting for the command to finish.  Useful for long-running
commands and AI-driven debug loops that want to react to partial
output.  Press Ctrl+C to send a TypeExecCancel and kill the remote
process.`,
		Args: cobra.MinimumNArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			deviceID := args[0]
			command := strings.Join(args[1:], " ")

			c := newClient()
			defer c.Close()

			opts := cli.ExecOptions{Shell: shell}

			if !stream {
				result, err := c.ExecOpts(deviceID, command, opts)
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					os.Exit(1)
				}
				if result.Stdout != "" {
					fmt.Print(result.Stdout)
				}
				if result.Stderr != "" {
					fmt.Fprint(os.Stderr, result.Stderr)
				}
				os.Exit(result.ExitCode)
			}

			_, events, cancel, err := c.ExecStream(deviceID, command, opts)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			// Forward Ctrl+C to the remote process via TypeExecCancel.
			// The first SIGINT triggers a clean cancel; a second within
			// 2s falls through to a hard exit so a hung agent doesn't
			// trap the operator on their own terminal.
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, os.Interrupt)
			go func() {
				<-sig
				fmt.Fprintln(os.Stderr, "\n  cancelling remote exec... (press Ctrl+C again to force-quit local CLI)")
				_ = cancel()
				<-sig
				fmt.Fprintln(os.Stderr, "  force-quit")
				os.Exit(130)
			}()
			defer signal.Stop(sig)

			exit := 0
			for ev := range events {
				if ev.Stdout != "" {
					fmt.Print(ev.Stdout)
				}
				if ev.Stderr != "" {
					fmt.Fprint(os.Stderr, ev.Stderr)
				}
				if ev.Err != nil {
					fmt.Fprintf(os.Stderr, "stream error: %v\n", ev.Err)
					os.Exit(1)
				}
				if ev.Final {
					exit = ev.ExitCode
				}
			}
			os.Exit(exit)
		},
	}
	cmd.Flags().StringVar(&shell, "shell", "", "shell to run the command in (cmd|powershell on Windows; sh|bash on unix). Empty = platform default.")
	cmd.Flags().BoolVar(&stream, "stream", false, "stream output incrementally instead of waiting for the command to finish")
	return cmd
}

func pullCmd() *cobra.Command {
	var quiet bool
	cmd := &cobra.Command{
		Use:   "pull <device-id> <remote-path> <local-path>",
		Short: "Download a file from a remote device (max 1 GiB)",
		Long: `Download a file from a remote device, streaming chunks back over
the existing relay connection.  The remote agent reads the file in 1 MiB
chunks, so total transfer time scales linearly with file size; no need
to chain "exec cat > /tmp/x" + push the way v1 required.

Progress is printed to stderr by default (one line per chunk, overwriting
itself) so stdout stays clean for piping the file size on completion.
Pass --quiet to suppress progress entirely.`,
		Args: cobra.ExactArgs(3),
		Run: func(cmd *cobra.Command, args []string) {
			deviceID := args[0]
			remotePath := args[1]
			localPath := args[2]

			c := newClient()
			defer c.Close()

			var progress cli.PullProgress
			if !quiet && isTerminal(os.Stderr) {
				progress = func(written, total int64) {
					if total > 0 {
						pct := float64(written) / float64(total) * 100
						fmt.Fprintf(os.Stderr, "\r  pulling: %s / %s (%.0f%%)   ",
							humanBytes(written), humanBytes(total), pct)
					} else {
						fmt.Fprintf(os.Stderr, "\r  pulling: %s   ", humanBytes(written))
					}
				}
			}

			n, err := c.PullFileWithProgress(deviceID, remotePath, localPath, progress)
			if progress != nil {
				fmt.Fprint(os.Stderr, "\r")
				fmt.Fprint(os.Stderr, strings.Repeat(" ", 60))
				fmt.Fprint(os.Stderr, "\r")
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Pulled %s to %s\n", humanBytes(n), localPath)
		},
	}
	cmd.Flags().BoolVar(&quiet, "quiet", false, "suppress per-chunk progress output")
	return cmd
}

// humanBytes formats a byte count as a short human-readable string.
// 1024-based units to match Windows Explorer / ls -lh.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}

// isTerminal reports whether the given file descriptor is connected to
// a TTY (and thus capable of \r-based line rewriting).  Pipes and
// redirects fall through to plain non-progress output, which keeps
// CI / log-capture scenarios readable.
func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	return (stat.Mode() & os.ModeCharDevice) != 0
}

func pushCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "push <device-id> <local-file> <remote-path>",
		Short: "Push a file to remote device (max 32 MiB)",
		Args:  cobra.ExactArgs(3),
		Run: func(cmd *cobra.Command, args []string) {
			deviceID := args[0]
			localFile := args[1]
			remotePath := args[2]

			c := newClient()
			defer c.Close()

			result, err := c.PushFile(deviceID, localFile, remotePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}

			if result.Success {
				fmt.Println(result.Stdout)
			} else {
				fmt.Fprintf(os.Stderr, "Push failed: %s\n", result.Error)
				os.Exit(1)
			}
		},
	}
}

func shellCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "shell <device-id>",
		Short: "Interactive remote shell",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			deviceID := args[0]

			c := newClient()
			defer c.Close()

			fmt.Printf("Connected to %s. Type 'exit' to quit.\n", deviceID)

			scanner := bufio.NewScanner(os.Stdin)
			for {
				fmt.Printf("%s> ", deviceID)
				if !scanner.Scan() {
					break
				}

				command := strings.TrimSpace(scanner.Text())
				if command == "" {
					continue
				}
				if command == "exit" || command == "quit" {
					break
				}

				result, err := c.Exec(deviceID, command)
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					continue
				}

				if result.Stdout != "" {
					fmt.Print(result.Stdout)
				}
				if result.Stderr != "" {
					fmt.Fprint(os.Stderr, result.Stderr)
				}
				if result.ExitCode != 0 {
					fmt.Fprintf(os.Stderr, "(exit code: %d)\n", result.ExitCode)
				}
			}
		},
	}
}
