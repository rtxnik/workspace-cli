package cmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/rtxnik/workspace-cli/internal/procx"
	"github.com/spf13/cobra"
)

// agentsUpdatePath is the script ws agents-update runs, as GitHub's API names
// it. The ref is a constant on purpose: the script runs on the Mac with the
// owner's rights, and stable holds only what the owner released.
const agentsUpdatePath = "repos/rtxnik/ai-agents-infra/contents/scripts/update-all.sh?ref=stable"

// timeoutAgentsUpdateDownload bounds the download alone. The script itself
// runs unbounded.
const timeoutAgentsUpdateDownload = 60 * time.Second

var agentsUpdateCmd = &cobra.Command{
	Use:   "agents-update [name...]",
	Short: "Update the agent layer in workspaces",
	Long: `Update the agent layer in the named workspaces, or in every one devpod lists.

ws downloads the released update script (scripts/update-all.sh from the stable branch of rtxnik/ai-agents-infra) on every run and runs it. The script takes the workspaces one at a time, skips the stopped ones and prints a summary.

It prints the name of a workspace, then nothing until that workspace is done. That can take up to three minutes and does not mean it hangs. Ctrl-C stops it.

It needs devpod, jq, and gh signed in to an account that can read rtxnik/ai-agents-infra.

Exit codes:
  0: nothing needs a look
  1: a workspace needs a look, or ws was given a flag it does not know
  2: a wrong name, no workspaces, a missing program, or no script to run
  130: stopped by Ctrl-C`,
	Args:        cobra.ArbitraryArgs,
	Annotations: wsAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		script, err := downloadAgentsUpdate(cmd.Context())
		if err != nil {
			return err
		}
		bash, err := exec.LookPath("bash")
		if err == nil {
			// bash takes this process over, so the terminal, Ctrl-C and the
			// exit code are the script's own. Exec returns only when it fails.
			// The names go as typed: the script checks them against devpod's.
			err = syscall.Exec(bash, append([]string{"bash", "-c", script, "agents-update"}, args...), os.Environ())
		}
		return agentsUpdateNotStarted(output.Problem{Title: "The update script could not be started", Cause: err.Error()})
	},
}

// downloadAgentsUpdate returns the whole update script, or the error that
// stops the command before anything has run.
func downloadAgentsUpdate(ctx context.Context) (string, error) {
	// procx.Run has this deadline too; here it tells a timeout, which reads as
	// "signal: killed", from gh's own failure.
	ctx, cancel := context.WithTimeout(ctx, timeoutAgentsUpdateDownload)
	defer cancel()
	out, err := procx.Run(ctx, timeoutAgentsUpdateDownload, "gh", "api", "-H", "Accept: application/vnd.github.raw", agentsUpdatePath)
	if errors.Is(err, exec.ErrNotFound) {
		return "", agentsUpdateNotStarted(output.Problem{
			Title: "gh not found",
			Cause: "The update script is downloaded through gh, the GitHub CLI.",
			Steps: []output.Remedy{{Label: "Install it", Cmd: "brew install gh"}, {Label: "Sign in", Cmd: "gh auth login"}},
		})
	}
	var cause string
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		cause = "gh did not finish in time"
	case errors.As(err, &exit) && len(exit.Stderr) > 0:
		cause = strings.TrimSpace(string(exit.Stderr))
	case err != nil:
		cause = "gh: " + err.Error()
	case strings.TrimSpace(string(out)) == "":
		cause = "gh returned an empty script"
	default:
		return string(out), nil
	}
	return "", agentsUpdateNotStarted(output.Problem{
		Title: "The update script could not be downloaded",
		Cause: cause,
		Facts: []output.Fact{{K: "Script", V: agentsUpdatePath}},
		Steps: []output.Remedy{{Label: "Check the sign-in", Cmd: "gh auth status"}},
	})
}

// agentsUpdateNotStarted carries p with exit code 2, the script's own for a
// run that could not start. Exit 1 would read as its "a workspace needs a look".
func agentsUpdateNotStarted(p output.Problem) error {
	return &output.ProblemError{P: p, Err: &cliErrorWithExit{code: 2, msg: p.Title}}
}

func init() {
	rootCmd.AddCommand(agentsUpdateCmd)
}
