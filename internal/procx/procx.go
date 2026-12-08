// Package procx owns the "run a command under a hard deadline and capture its
// output" primitive shared across the codebase. It lives in its own leaf
// package (no internal imports) so any consumer — docker, workspace, cmd —
// can use the same bounded-exec discipline without import cycles (mirrors the
// internal/fsutil leaf precedent).
//
// Deliberately NOT provided here: streaming/interactive shell-outs
// (devpod ssh/logs/up and docker build wire Stdout/Stderr to the terminal).
// Streaming callers own their deadlines.
package procx

import (
	"context"
	"os/exec"
	"time"
)

// Bound the drain of pipes inherited by grandchildren after the command exits.
const pipeGrace = 100 * time.Millisecond

// Run executes name+args under a hard deadline and returns stdout only
// (stdlib Output semantics: on failure, captured stderr arrives in
// *exec.ExitError.Stderr). The effective deadline is the earlier of the
// caller ctx's own deadline and now+timeout, so a wedged binary can hang
// neither this call nor the caller's larger operation.
//
// Errors are returned UNWRAPPED so callers keep stdlib error semantics:
// errors.Is(err, exec.ErrNotFound), errors.As(&exec.ExitError), and the
// exact error text end users already see.
func Run(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	return RunEnv(ctx, timeout, nil, name, args...)
}

// RunEnv is Run with an explicit environment. A nil environment is inherited.
func RunEnv(ctx context.Context, timeout time.Duration, env []string, name string, args ...string) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, name, args...)
	cmd.Env = env
	cmd.WaitDelay = pipeGrace
	return cmd.Output()
}

// RunCombined executes name+args under the same deadline discipline as Run
// and returns interleaved stdout+stderr (stdlib CombinedOutput semantics) —
// for callers that surface merged diagnostics, e.g. docker exec wrappers.
// Errors are returned unwrapped, exactly as Run.
func RunCombined(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(tctx, name, args...)
	cmd.WaitDelay = pipeGrace
	return cmd.CombinedOutput()
}
