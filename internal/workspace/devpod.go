package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/rtxnik/workspace-cli/internal/output"
)

// Timeouts for devpod shell-outs. Probe/query commands get a short bound;
// lifecycle mutations a longer one. Provisioning/streaming/interactive commands
// (up, code, logs, ssh) intentionally run unbounded.
const (
	timeoutProbe     = 10 * time.Second
	timeoutLifecycle = 60 * time.Second
)

// devpodBin is the devpod executable name. A package var so tests can point it
// at a stand-in (e.g. `sleep`) without devpod installed.
var devpodBin = "devpod"

// DevpodUp starts a workspace using devpod. Provisioning streams progress and can
// legitimately take minutes -- run unbounded. The child writes to log, a step
// runner task's log, or to the terminal when log is nil; so do DevpodStop's
// and DevpodDelete's.
func DevpodUp(source, endpoint string, log *output.Log) error {
	return devpodExec(0, log, localDockerArgs([]string{"up", source}, endpoint)...)
}

func localDockerArgs(args []string, endpoint string) []string {
	if endpoint != "" {
		return append(args, "--provider", "docker", "--provider-option", "DOCKER_HOST="+endpoint)
	}
	return args
}

// DevpodStop stops a running workspace.
func DevpodStop(name string, log *output.Log) error {
	return devpodExec(timeoutLifecycle, log, "stop", name)
}

// DevpodDelete removes a workspace from devpod.
func DevpodDelete(ctx context.Context, name string, log *output.Log) error {
	ids, err := devpodIDs(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(ids, name) {
		return nil
	}
	return devpodExec(timeoutLifecycle, log, "delete", name)
}

// DevpodSSH opens an SSH session to a workspace.
// It connects stdin/stdout/stderr for interactive use. Interactive session --
// intentionally unbounded (a deadline would kill a live SSH session).
func DevpodSSH(name, endpoint string) error {
	cmd := devpodSSHCommand(context.Background(), name, endpoint)
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

func devpodSSHCommand(ctx context.Context, name, endpoint string, extra ...string) *exec.Cmd {
	args := []string{"ssh", name}
	if endpoint != "" {
		args = append(args, "--provider", "docker")
	}
	cmd := exec.CommandContext(ctx, devpodBin, append(args, extra...)...)
	if endpoint != "" {
		cmd.Env = append(dockerProviderEnv(), "DOCKER_HOST="+endpoint)
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd
}

// DevpodJournal reads the running workspace journal over the validated endpoint.
func DevpodJournal(ctx context.Context, name, endpoint string, follow bool) error {
	command := "journalctl --user -n 50 --no-pager"
	if follow {
		command += " -f"
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	if err := devpodSSHCommand(ctx, name, endpoint, "--command", command).Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return DevpodLogs(name)
	}
	return nil
}

// DevpodCode opens a workspace in VS Code. Provisions + streams -- run unbounded.
func DevpodCode(name, endpoint string) error {
	return devpodExec(0, nil, localDockerArgs([]string{"up", name, "--ide", "vscode"}, endpoint)...)
}

// DevpodLogs shows workspace logs from devpod. Streaming output -- run unbounded.
func DevpodLogs(name string) error {
	return devpodExec(0, nil, "logs", name)
}

func dockerProviderEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(value string) bool {
		return strings.HasPrefix(value, "DOCKER_CONTEXT=") || strings.HasPrefix(value, "DOCKER_HOST=")
	})
}

// devpodExec runs `devpod <args...>`, its stdout and stderr both wired to log's
// file, or to the terminal's when log is nil. A positive timeout bounds the
// command with a hard deadline; timeout <= 0 runs it unbounded (for
// streaming/provisioning commands whose progress is visible and Ctrl-C-able).
func devpodExec(timeout time.Duration, log *output.Log, args ...string) error {
	var cmd *exec.Cmd
	if timeout > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd = exec.CommandContext(ctx, devpodBin, args...)
	} else {
		cmd = exec.Command(devpodBin, args...)
	}
	if slices.Contains(args, "--provider-option") {
		cmd.Env = dockerProviderEnv()
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if log != nil {
		cmd.Stdout, cmd.Stderr = log.File(), log.File()
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("devpod %s: %w", args[0], err)
	}
	return nil
}
