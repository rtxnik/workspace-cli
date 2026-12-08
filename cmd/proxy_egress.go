package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/docker"
	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/rtxnik/workspace-cli/internal/proxyrecipe"
	"github.com/spf13/cobra"
)

// The release linker leaves this empty. Only the pinned CI fixture build sets it.
var legacyDatapathBuild string

// The pinned CI baseline exercises the old single-bridge TPROXY fixture.
// Workspace generation never accepts that topology. Production commands
// use the isolated stack even when the matching local assets are absent.
var legacyDatapathFixture = func(cmd *cobra.Command, cfg config.Config) bool {
	if legacyDatapathBuild != "pinned-ci" || os.Getenv("CI") != "true" || cfg.ProxyImage != "ws-proxy:gate" || cmd.Flags().Changed("mode") {
		return false
	}
	pin, err := proxyrecipe.Verify(cfg.ProfilesDir)
	return err == nil && pin.OK
}

func egressMode(cmd *cobra.Command) (config.EgressMode, error) {
	value, err := cmd.Flags().GetString("mode")
	if err != nil {
		return config.EgressPrimary, nil
	}
	return config.ParseEgressMode(value)
}

var (
	manageEgress         = docker.ManageStack
	checkEgressConnected = docker.StackConnected
)

func egressMutation(cmd *cobra.Command, cfg config.Config, action docker.EgressAction, version string) error {
	mode, err := egressMode(cmd)
	if err != nil {
		return err
	}
	noWait, _ := cmd.Flags().GetBool("no-wait")
	allowDrift, _ := cmd.Flags().GetBool("allow-drift")
	if noWait || allowDrift {
		return errors.New("isolated proxy commands require pinned assets and healthy services; remove --no-wait or --allow-drift")
	}
	if action != docker.EgressUp {
		force, _ := cmd.Flags().GetBool("force")
		if !force {
			workspaces, err := checkEgressConnected(cmd.Context(), cfg, mode, action)
			if err != nil {
				return err
			}
			if len(workspaces) > 0 {
				ok, err := warnConfirmFn("Continue?", fmt.Sprintf("This will interrupt networking for %d workspace container(s).", len(workspaces)))
				if err != nil {
					return promptProblem(cmd, cmd.Flags().Args(), err, confirmNoTerminal, "force")
				}
				if !ok {
					output.Info("Aborted")
					return nil
				}
			}
		}
	}
	return output.Run(output.Task{Title: fmt.Sprintf("%s proxy %s", mode, action), Run: func(log *output.Log) error {
		return manageEgress(cmd.Context(), cfg, mode, action, version, log)
	}})
}

func egressUpProblem(cmd *cobra.Command, err error) error {
	mode, modeErr := egressMode(cmd)
	if modeErr != nil {
		return modeErr
	}
	return &output.ProblemError{Err: err, P: output.Problem{
		Title: "Failed to start proxy",
		Cause: err.Error(),
		Steps: []output.Remedy{
			{Label: "Check prerequisites", Cmd: "ws proxy check --mode " + string(mode)},
			{Label: "Show stack status", Cmd: "ws proxy status --mode " + string(mode)},
		},
	}}
}

func egressStatus(cmd *cobra.Command) error {
	mode, err := egressMode(cmd)
	if err != nil {
		return err
	}
	report, err := docker.StackStatus(cmd.Context(), mode)
	if err != nil {
		return err
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	if asJSON {
		return output.WriteJSON(cmd.OutOrStdout(), report)
	}
	for _, service := range report {
		text := "present"
		switch {
		case !service.Present:
			text = "missing"
		case service.Health != "":
			text = service.Health
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s  %s\n", service.Name, text); err != nil {
			return err
		}
	}
	return nil
}

func egressCheck(cmd *cobra.Command, cfg config.Config, running bool) error {
	mode, err := egressMode(cmd)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if running {
		_, err = docker.StackReady(ctx, cfg, mode, "")
	} else {
		err = docker.CheckStackInstall(ctx, cfg, mode)
	}
	asJSON, _ := cmd.Flags().GetBool("json")
	if asJSON {
		if writeErr := output.WriteJSON(cmd.OutOrStdout(), struct {
			OK    bool              `json:"ok"`
			Mode  config.EgressMode `json:"mode"`
			Check string            `json:"check"`
		}{err == nil, mode, "stack prerequisites and service health"}); writeErr != nil {
			return writeErr
		}
	}
	if err != nil {
		return err
	}
	if !asJSON {
		if running {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s proxy and required guards are healthy\n", mode)
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s proxy assets, profile and network preflight passed\n", mode)
		}
	}
	return err
}

func egressTest(cmd *cobra.Command, cfg config.Config) error {
	mode, err := egressMode(cmd)
	if err != nil {
		return err
	}
	name, _ := cmd.Flags().GetString("workspace")
	result, probeErr := docker.ProbeStack(cmd.Context(), cfg, mode, name)
	asJSON, _ := cmd.Flags().GetBool("json")
	if asJSON {
		if err := output.WriteJSON(cmd.OutOrStdout(), result); err != nil {
			return err
		}
	}
	if probeErr != nil {
		return probeErr
	}
	if !asJSON {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s uses the expected %s exit and resolver, with no IPv6 default route\n", result.Workspace, mode)
	}
	return err
}

func egressLogs(cmd *cobra.Command) error {
	mode, err := egressMode(cmd)
	if err != nil {
		return err
	}
	guard, _ := cmd.Flags().GetBool("guard")
	text, err := docker.StackLogs(cmd.Context(), mode, guard)
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(cmd.OutOrStdout(), text)
	return err
}

var proxyRecoverCmd = &cobra.Command{
	Use:   "recover",
	Short: "Restore the isolated proxy and its guard",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		cmd.SilenceUsage = true
		return egressMutation(cmd, config.Load(), docker.EgressRecover, "")
	},
}
