package cmd

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/docker"
	"github.com/rtxnik/workspace-cli/internal/hysteria2"
	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/rtxnik/workspace-cli/internal/proxyengine"
	"github.com/rtxnik/workspace-cli/internal/vless"
	"github.com/rtxnik/workspace-cli/internal/xrayconf"
	"github.com/spf13/cobra"
)

var proxyAnnotation = map[string]string{"group": "proxy"}

func noEgressArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 1 && (args[0] == "primary" || args[0] == "residential") {
		return fmt.Errorf("select the proxy using --mode %s", args[0])
	}
	return cobra.NoArgs(cmd, args)
}

var proxyCmd = &cobra.Command{
	Use:         "proxy",
	Short:       "Proxy management commands",
	Annotations: proxyAnnotation,
}

var proxyUpCmd = &cobra.Command{
	Use:   "up",
	Args:  noEgressArgs,
	Short: "Start the proxy container",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			if err := egressMutation(cmd, cfg, docker.EgressUp, ""); err != nil {
				return egressUpProblem(cmd, err)
			}
			return nil
		}
		noWait, _ := cmd.Flags().GetBool("no-wait")

		tasks := []output.Task{
			{Title: "Starting proxy", Run: func(*output.Log) error {
				return docker.ProxyUp(cfg)
			}},
		}
		if !noWait {
			tasks = append(tasks, output.Task{
				Title: "Waiting for health check",
				Run: func(*output.Log) error {
					return docker.WaitForHealth(cfg, docker.ProxyHealthBudget)
				},
			})
		}
		tasks = append(tasks, output.Task{
			Title: "Fixing workspace routes",
			Run: func(*output.Log) error {
				rep, err := docker.ProxyFixRoutes(cfg)
				if err != nil {
					return err
				}
				// Partial failure = degraded, non-zero outcome (a workspace
				// egressing DIRECT must not render a green screen).
				return rep.Err()
			},
		})

		if err := output.Run(tasks...); err != nil {
			return upProblem(err)
		}
		return nil
	},
}

var proxyDownCmd = &cobra.Command{
	Use:   "down",
	Args:  noEgressArgs,
	Short: "Stop the proxy container",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			return egressMutation(cmd, cfg, docker.EgressDown, "")
		}
		force, _ := cmd.Flags().GetBool("force")
		if !force {
			if proceed, err := confirmProxyMutation(cmd, cfg); !proceed {
				return err
			}
		}

		return output.Run(output.Task{Title: "Stopping proxy", Run: func(*output.Log) error {
			return docker.ProxyDown(cfg)
		}})
	},
}

var proxyStatusCmd = &cobra.Command{
	Use:   "status",
	Args:  noEgressArgs,
	Short: "Show proxy container status",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			return egressStatus(cmd)
		}
		st, err := docker.ProxyStatus(cfg)
		if err != nil {
			return err
		}

		jsonFlag, _ := cmd.Flags().GetBool("json")
		if jsonFlag {
			prot, perr := docker.WorkspaceRouteProtection(cfg)
			scanErr := ""
			if perr != nil {
				scanErr = perr.Error()
			}
			return output.WriteJSON(cmd.OutOrStdout(), struct {
				Running             bool                      `json:"running"`
				Health              string                    `json:"health"`
				Uptime              string                    `json:"uptime"`
				Image               string                    `json:"image"`
				Network             string                    `json:"network"`
				ConnectedWorkspaces []string                  `json:"connectedWorkspaces"`
				WorkspaceProtection []workspaceProtectionJSON `json:"workspaceProtection"`
				ProtectionScanError string                    `json:"protectionScanError,omitempty"`
			}{
				Running:             st.Running,
				Health:              st.Health,
				Uptime:              st.Uptime,
				Image:               st.Image,
				Network:             cfg.ProxyNetwork,
				ConnectedWorkspaces: protectionNames(prot),
				WorkspaceProtection: protectionJSON(prot),
				ProtectionScanError: scanErr,
			})
		}

		prot, perr := docker.WorkspaceRouteProtection(cfg)
		var blocks []reportBlock
		for _, kv := range proxyStatusReport(st, cfg, prot, perr) {
			blocks = append(blocks, kv)
		}
		return writeReport(cmd.OutOrStdout(), output.Out(), blocks...)
	},
}

var proxyCheckCmd = &cobra.Command{
	Use:   "check",
	Args:  noEgressArgs,
	Short: "Verify proxy prerequisites",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			return egressCheck(cmd, cfg, false)
		}
		report := proxyCheckReport(docker.ProxyCheck(cfg))
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), report.Render(output.Out())); err != nil {
			return err
		}
		// A prerequisite that is not ok fails the command, so that
		// `ws proxy check && ws proxy up` stops here. The report says why.
		for _, it := range report.Items {
			if it.State != output.StateOK {
				return &cliErrorWithExit{code: 1, msg: ""}
			}
		}
		return nil
	},
}

var proxyLogsCmd = &cobra.Command{
	Use:   "logs",
	Args:  noEgressArgs,
	Short: "Show proxy container logs",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			return egressLogs(cmd)
		}
		logs, err := docker.ProxyLogs(cfg, 50)
		if err != nil {
			return err
		}
		fmt.Print(logs)
		return nil
	},
}

var proxyRebuildCmd = &cobra.Command{
	Use:   "rebuild",
	Args:  noEgressArgs,
	Short: "Rebuild proxy image from scratch",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			return egressMutation(cmd, cfg, docker.EgressRebuild, "")
		}
		force, _ := cmd.Flags().GetBool("force")
		if !force {
			if proceed, err := confirmProxyMutation(cmd, cfg); !proceed {
				return err
			}
		}
		allowDrift, _ := cmd.Flags().GetBool("allow-drift")

		return output.Run(
			output.Task{Title: "Building proxy image", Run: func(log *output.Log) error {
				return docker.BuildProxyImage(cfg, "", allowDrift, log)
			}},
			output.Task{Title: "Recreating container", Run: func(*output.Log) error {
				st, _ := docker.ProxyStatus(cfg)
				if st.Running {
					return docker.ProxyRecreate(cfg)
				}
				return nil
			}},
			output.Task{Title: "Waiting for health check", Run: func(*output.Log) error {
				// Redundant after the transactional ProxyRecreate (which verifies
				// health internally) but benign; kept for the non-recreate cold
				// path. Removing it is an optional follow-up (spec §10).
				return docker.WaitForHealth(cfg, docker.ProxyHealthBudget)
			}},
			output.Task{Title: "Cleaning old images", Run: func(*output.Log) error {
				return docker.PruneImages()
			}},
		)
	},
}

// proxyTestProbeFn and proxyTestProbeDNSFn are ws proxy test's two probes —
// the TCP exit-IP comparison and the UDP/DNS leg — as package vars, so that a
// test can run the command with a tunnel, a leak or a down tunnel and no
// network.
var (
	proxyTestProbeFn    = func(cfg config.Config) (proxyengine.ProbeResult, error) { return proxyengine.Default().Probe(cfg) }
	proxyTestProbeDNSFn = proxyengine.ProbeDNS
)

var proxyTestCmd = &cobra.Command{
	Use:   "test",
	Args:  noEgressArgs,
	Short: "Check routing, DNS and public exit from a running workspace",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			return egressTest(cmd, cfg)
		}
		// --json is read first: its consumers parse stdout and may merge
		// stderr into it, so it writes no progress line.
		jsonFlag, _ := cmd.Flags().GetBool("json")
		st, err := docker.ProxyStatus(cfg)
		if err != nil || !st.Running {
			return errors.New("proxy is not running — start it first: ws proxy up")
		}

		if !jsonFlag {
			output.Info("Probing tunnel (comparing direct vs proxied exit IP)...")
		}

		result, err := proxyTestProbeFn(cfg)
		if err != nil {
			return fmt.Errorf("probe failed: %s", err)
		}

		// The UDP/DNS leg (H10) proves the non-TCP path is tunnelled too. It
		// runs only when the TCP tunnel holds, under --json as on the screen,
		// so that automation keying on the JSON sees a leak the operator
		// would (SEC2-02); one decision, testDNSVerdict, sets the verdict
		// of both and the exit code.
		var dnsExit string
		if result.Tunneled {
			if !jsonFlag {
				output.Info("Probing UDP/DNS...")
			}
			dnsRes, _ := proxyTestProbeDNSFn(cfg)
			dnsExit = dnsRes.ExitIP
		}
		verdict, exitNonZero := testDNSVerdict(result, dnsExit)
		if jsonFlag {
			if err := output.WriteJSON(cmd.OutOrStdout(), testJSONResult{
				DirectIP:  result.DirectIP,
				ProxiedIP: result.ProxiedIP,
				Tunneled:  result.Tunneled,
				LatencyMs: result.Latency.Milliseconds(),
				DNS:       verdict,
				DNSExitIP: dnsExit,
			}); err != nil {
				return err
			}
		} else if err := writeReport(cmd.OutOrStdout(), output.Out(), tunnelReport(result, dnsExit)); err != nil {
			return err
		}
		if exitNonZero {
			return &cliErrorWithExit{code: 1, msg: ""}
		}
		return nil
	},
}

var proxyDebugCmd = &cobra.Command{
	Use:   "debug <on|off>",
	Short: "Toggle debug logging",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()

		// The mode is checked before the gate, so that a wrong one is said
		// whatever the proxy's state, and never asked about.
		var level string
		switch args[0] {
		case "on":
			level = "debug"
		case "off":
			level = "warning"
		default:
			return errors.New("usage: ws proxy debug <on|off>")
		}

		if !legacyDatapathFixture(cmd, cfg) {
			return errors.New("isolated proxy logs omit Xray configuration and upstream credentials; use ws proxy logs")
		}

		force, _ := cmd.Flags().GetBool("force")
		if !force {
			if proceed, err := confirmProxyMutation(cmd, cfg); !proceed {
				return err
			}
		}

		if err := setXrayLogLevel(cfg, level); err != nil {
			return err
		}
		output.Success(fmt.Sprintf("Log level set to %q", level))

		// Restart proxy if running.
		st, _ := docker.ProxyStatus(cfg)
		if st.Running {
			output.Info("Restarting proxy...")
			if err := docker.ProxyRestart(cfg); err != nil {
				return err
			}
			output.Success("Proxy restarted")
		}
		return nil
	},
}

var proxyUpdateCmd = &cobra.Command{
	Use:   "update [version]",
	Short: "Update xray-core version",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			version := ""
			if len(args) != 0 {
				version = args[0]
			}
			return egressMutation(cmd, cfg, docker.EgressUpdate, version)
		}

		version := ""
		if len(args) > 0 {
			version = args[0]
		} else {
			output.Info("Fetching latest xray-core version...")
			v, err := fetchLatestXrayVersion()
			if err != nil {
				return err
			}
			version = v
			output.Detail(fmt.Sprintf("Latest: %s", version))
		}

		force, _ := cmd.Flags().GetBool("force")
		if !force {
			if proceed, err := confirmProxyMutation(cmd, cfg); !proceed {
				return err
			}
		}

		if err := output.Run(output.Task{
			Title: fmt.Sprintf("Building proxy image with xray-core %s", version),
			Run:   func(log *output.Log) error { return docker.BuildProxyImage(cfg, version, false, log) },
		}); err != nil {
			return err
		}

		// Recreate proxy container to use the new image. A failed recreate now
		// rolls back to the previous proxy (transactional), so surface that the
		// previous version is still serving rather than a bare warning.
		output.Info("Recreating proxy with the new image...")
		if m, warn := recreateUpdateOutcome(docker.ProxyRecreate(cfg)); warn {
			output.Warn(m)
		} else {
			output.Success(m)
		}
		return nil
	},
}

var proxyFixRoutesCmd = &cobra.Command{
	Use:   "fix-routes",
	Args:  cobra.NoArgs,
	Short: "Fix default routes in workspace containers after reboot",
	Long:  "Restores the default route via proxy in all workspace containers on the proxy network. Useful after a system reboot when Docker restarts containers without running devcontainer lifecycle hooks.",
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if !legacyDatapathFixture(cmd, cfg) {
			return fmt.Errorf("the guard owns protected workspace routes; use ws proxy recover --mode %s", cmd.Flag("mode").Value.String())
		}
		st, err := docker.ProxyStatus(cfg)
		if err != nil || !st.Running {
			return errors.New("Proxy is not running. Start it first: ws proxy up") //nolint:staticcheck // ST1005: operator-facing text, printed verbatim by the root
		}

		rep, err := docker.ProxyFixRoutes(cfg)
		if err != nil {
			return err
		}
		switch {
		case rep.Attempted == 0:
			output.Info("No workspace containers found on proxy network")
		case rep.Fixed == rep.Attempted:
			output.Success(fmt.Sprintf("Fixed routes in %d container(s)", rep.Fixed))
		default:
			for _, f := range rep.Failures {
				output.Warn(f)
			}
			return fmt.Errorf("Fixed routes in %d of %d container(s)", rep.Fixed, rep.Attempted) //nolint:staticcheck // ST1005: operator-facing text, printed verbatim by the root
		}
		return nil
	},
}

var proxyInitCmd = &cobra.Command{
	Use:   "init <proxy-uri>",
	Short: "Generate xray config from a VLESS or Hysteria2 URI",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		uri := args[0]

		scheme, _, ok := strings.Cut(uri, "://")
		if !ok {
			return errors.New("unsupported URI scheme (want vless://, hysteria2://, or hy2://)")
		}
		switch strings.ToLower(scheme) {
		case "vless":
			parsed, err := vless.Parse(uri)
			if err != nil {
				return err
			}
			target, _, rerr := xrayconf.ResolveConfigTarget(cfg.XrayConfig, xrayConfigRoots(cfg))
			if rerr != nil {
				return rerr
			}
			if err := vless.WriteNewConfig(target, parsed); err != nil {
				return err
			}
			output.Success(fmt.Sprintf("Config written to %s", cfg.XrayConfig))
			output.Detail(fmt.Sprintf("Transport: %s, Security: %s", parsed.Network, parsed.Security))
		case "hysteria2", "hy2":
			parsed, err := hysteria2.Parse(uri)
			if err != nil {
				return err
			}
			if parsed.AllowInsecure && parsed.PinSHA256 == "" {
				output.Warn("hysteria2 'insecure' is unsupported on xray-core v26.2.6; ignoring. For a self-signed endpoint, pin the cert: add ?pinSHA256=<sha256> (run 'ws proxy doctor' to print it).")
			}
			target, _, rerr := xrayconf.ResolveConfigTarget(cfg.XrayConfig, xrayConfigRoots(cfg))
			if rerr != nil {
				return rerr
			}
			if err := hysteria2.WriteNewConfig(target, parsed); err != nil {
				return err
			}
			output.Success(fmt.Sprintf("Config written to %s", cfg.XrayConfig))
			output.Detail("Transport: hysteria, Security: tls")
		default:
			return errors.New("unsupported URI scheme (want vless://, hysteria2://, or hy2://)")
		}
		return nil
	},
}

// warnConfirmFn is the confirmation seam: production wires to
// output.Confirm; tests override it to decide the operator's answer, or the
// contract's error, without a TTY. The connected-workspace enumeration reuses
// the package's existing proxyConnectedContainersFn seam (declared in
// proxy_doctor.go) — it is NOT redeclared here.
var warnConfirmFn = output.Confirm

// errAborted signals the operator declined a mutation at the connected-workspace
// prompt. Every mutator turns it into the same clean no-op — "Aborted" on stderr
// and exit 0 — through confirmProxyMutation.
var errAborted = errors.New("aborted by user")

// warnProxyConnected gates a mutating proxy operation on operator confirmation
// when workspaces still share the proxy network.
//
//   - genuine enumeration error -> fail-closed: return the error so the mutator
//     aborts rather than silently proceeding past an unknown blast radius.
//   - no connected workspaces (nil/empty) -> nil: proceed, no prompt.
//   - connected workspaces + operator declines -> errAborted.
//   - connected workspaces + operator confirms -> nil: proceed.
//   - connected workspaces + a prompt with no terminal, cancelled or failed ->
//     the prompt's error, as the contract returned it.
func warnProxyConnected(cfg config.Config) error {
	names, err := proxyConnectedContainersFn(cfg)
	if err != nil {
		return fmt.Errorf("cannot determine connected workspaces: %w", err)
	}
	if len(names) == 0 {
		return nil
	}

	desc := fmt.Sprintf("Active workspaces: %s\nThis will interrupt network for these workspaces.", strings.Join(names, ", "))
	ok, err := warnConfirmFn("Continue?", desc)
	if err != nil {
		return err
	}
	if !ok {
		return errAborted
	}
	return nil
}

// confirmProxyMutation gates cmd, a mutating proxy command, on the connected-
// workspace prompt; it is the one gate of all six. proceed is false when the
// command must stop: either the operator declined — "Aborted" has been
// printed and err is nil, so the command returns nil and exits 0 — or err
// says why: the connected workspaces could not be enumerated (fail-closed);
// the prompt had no terminal, and err is the Problem whose step is cmd's
// invocation with --force; or the prompt was cancelled or failed. Every
// caller is therefore
//
//	if proceed, err := confirmProxyMutation(cmd, cfg); !proceed {
//		return err
//	}
func confirmProxyMutation(cmd *cobra.Command, cfg config.Config) (proceed bool, err error) {
	if err := warnProxyConnected(cfg); err != nil {
		if errors.Is(err, errAborted) {
			output.Info("Aborted")
			return false, nil
		}
		return false, promptProblem(cmd, cmd.Flags().Args(), err, confirmNoTerminal, "force")
	}
	return true, nil
}

func init() {
	proxyCmd.PersistentFlags().String("mode", "primary", "Isolated proxy stack (primary or residential)")
	proxyLogsCmd.Flags().Bool("guard", false, "Show the selected guard's logs")
	proxyTestCmd.Flags().String("workspace", "", "DevPod label or Docker container name to probe")
	proxyRecoverCmd.Flags().BoolP("force", "f", false, "Skip confirmation for connected workspaces")
	proxyCmd.AddCommand(proxyRecoverCmd)
	proxyUpCmd.Flags().Bool("no-wait", false, "Skip health check wait after starting")
	proxyDownCmd.Flags().BoolP("force", "f", false, "Skip confirmation for connected workspaces")
	proxyRebuildCmd.Flags().BoolP("force", "f", false, "Skip confirmation for connected workspaces")
	proxyRebuildCmd.Flags().Bool("allow-drift", false, "Build even if the proxy recipe differs from the pinned known-good recipe")
	proxyRestartCmd.Flags().BoolP("force", "f", false, "Skip confirmation for connected workspaces")
	proxyRecreateCmd.Flags().BoolP("force", "f", false, "Skip confirmation for connected workspaces")
	proxyUpdateCmd.Flags().BoolP("force", "f", false, "Skip confirmation for connected workspaces")
	proxyDebugCmd.Flags().BoolP("force", "f", false, "Skip confirmation for connected workspaces")
	proxyCmd.AddCommand(proxyUpCmd)
	proxyCmd.AddCommand(proxyDownCmd)
	proxyCmd.AddCommand(proxyStatusCmd)
	proxyCmd.AddCommand(proxyCheckCmd)
	proxyCmd.AddCommand(proxyLogsCmd)
	proxyCmd.AddCommand(proxyRebuildCmd)
	proxyCmd.AddCommand(proxyTestCmd)
	proxyCmd.AddCommand(proxyDoctorCmd)
	proxyCmd.AddCommand(proxyDebugCmd)
	proxyCmd.AddCommand(proxyUpdateCmd)
	proxyCmd.AddCommand(proxyInitCmd)
	proxyCmd.AddCommand(proxyFixRoutesCmd)
	proxyCmd.AddCommand(proxyRestartCmd)
	proxyCmd.AddCommand(proxyRecreateCmd)
	proxyCmd.AddCommand(proxyUpgradeConfigCmd)
	proxyCmd.AddCommand(profileCmd)
	rootCmd.AddCommand(proxyCmd)
}

// recreateUpdateOutcome renders the operator-facing line after a transactional
// update recreate. A failed recreate now rolls back to the previous proxy, so a
// non-nil err means the previous version is still serving -- a warning, not a
// hard failure.
func recreateUpdateOutcome(err error) (msg string, isWarn bool) {
	if err != nil {
		return fmt.Sprintf("update rolled back -- still running previous version: %s", err), true
	}
	return "Proxy restarted with new version", false
}

// upProblem is the error a failed ws proxy up returns, carrying the Problem
// the root prints. A partial route-fix failure means the proxy IS running
// but one or more workspace containers kept a direct default route: a
// degraded outcome with a fact for each failed container, not a start
// failure. Any other failure is a start failure whose cause is the error and
// the failed step's last lines.
func upProblem(err error) error {
	var rf *docker.RouteFixError
	if errors.As(err, &rf) {
		facts := make([]output.Fact, 0, len(rf.Report.Failures))
		for _, f := range rf.Report.Failures {
			name, why, _ := strings.Cut(f, ": ")
			facts = append(facts, output.Fact{K: name, V: why})
		}
		return &output.ProblemError{Err: err, P: output.Problem{
			Title: fmt.Sprintf("Proxy is up, but workspace routes are degraded (%d of %d failed)",
				len(rf.Report.Failures), rf.Report.Attempted),
			Facts: facts,
			Steps: []output.Remedy{
				{Label: "Retry", Cmd: "ws proxy fix-routes"},
				{Label: "Diagnose", Cmd: "ws proxy doctor"},
			},
		}}
	}
	cause := err.Error()
	var te *output.TaskError
	if errors.As(err, &te) && len(te.Tail) > 0 {
		cause += "\n" + strings.Join(te.Tail, "\n")
	}
	return &output.ProblemError{Err: err, P: output.Problem{
		Title: "Failed to start proxy",
		Cause: cause,
		Steps: []output.Remedy{
			{Label: "Check config", Cmd: "ws proxy check"},
			{Label: "Initialize config", Cmd: "ws proxy init <proxy-uri>"},
			{Label: "Rebuild image", Cmd: "ws proxy rebuild"},
		},
	}}
}

// workspaceProtectionJSON is the per-workspace route-protection entry in
// `ws proxy status --json`. Status is "protected" | "unprotected" | "unknown".
type workspaceProtectionJSON struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// protectionStatusString maps a route-protection verdict to its stable JSON
// token.
func protectionStatusString(v docker.RouteProtectionVerdict) string {
	switch v {
	case docker.RouteProtected:
		return "protected"
	case docker.RouteUnprotected:
		return "unprotected"
	default:
		return "unknown"
	}
}

// protectionNames extracts the workspace names in scan order.
func protectionNames(prot []docker.RouteProtection) []string {
	names := make([]string, 0, len(prot))
	for _, p := range prot {
		names = append(names, p.Name)
	}
	return names
}

// protectionJSON projects the read-only route-protection scan into the JSON
// wire entries.
func protectionJSON(prot []docker.RouteProtection) []workspaceProtectionJSON {
	out := make([]workspaceProtectionJSON, 0, len(prot))
	for _, p := range prot {
		out = append(out, workspaceProtectionJSON{
			Name:   p.Name,
			Status: protectionStatusString(p.Verdict),
			Detail: p.Detail,
		})
	}
	return out
}

// protectionSummary produces the human status line for workspace route
// protection and reports whether any workspace is UNPROTECTED. UNPROTECTED
// takes priority (it is the actionable leak), then UNKNOWN, then all-protected;
// an empty scan yields no line. Pure.
func protectionSummary(prot []docker.RouteProtection) (line string, anyUnprotected bool) {
	var unprot, unknown, protd int
	for _, p := range prot {
		switch p.Verdict {
		case docker.RouteUnprotected:
			unprot++
		case docker.RouteUnknown:
			unknown++
		case docker.RouteProtected:
			protd++
		}
	}
	total := len(prot)
	if total == 0 {
		return "", false
	}
	switch {
	case unprot > 0:
		return fmt.Sprintf("%d of %d workspace(s) UNPROTECTED — route not via proxy (run: ws proxy fix-routes)", unprot, total), true
	case unknown > 0:
		return fmt.Sprintf("%d of %d workspace(s) protection UNKNOWN — route unreadable", unknown, total), false
	default:
		return fmt.Sprintf("%d workspace(s) protected — route via proxy", protd), false
	}
}

// testJSONResult is the machine-readable shape of `ws proxy test --json`. It is
// a backward-compatible superset of ProbeResult's wire form
// (directIP/proxiedIP/tunneled/latencyMs preserved verbatim) plus the UDP/DNS
// leg the human path already reports: dns is one of "tunneled", "leak",
// "inconclusive", or "skipped" (TCP tunnel down, DNS not probed); dnsExitIP is
// the resolver-observed exit IP ("" when inconclusive/skipped).
type testJSONResult struct {
	DirectIP  string `json:"directIP"`
	ProxiedIP string `json:"proxiedIP"`
	Tunneled  bool   `json:"tunneled"`
	LatencyMs int64  `json:"latencyMs"`
	DNS       string `json:"dns"`
	DNSExitIP string `json:"dnsExitIP,omitempty"`
}

// testDNSVerdict is the pure exit/verdict decision for `ws proxy test --json`,
// mirroring the human path's severity split so the JSON consumer is never
// weaker than the operator screen (SEC2-02): a broken TCP tunnel or a proven
// DNS leak is a non-zero outcome; an inconclusive DNS probe is its own verdict
// (never "tunneled"/green) but not a failure -- matching the human path, which
// treats an inconclusive UDP leg as advisory. dnsExit is "" when the DNS probe
// was inconclusive or not run.
func testDNSVerdict(result proxyengine.ProbeResult, dnsExit string) (verdict string, exitNonZero bool) {
	if !result.Tunneled {
		// TCP tunnel is down: the DNS leg is moot and not probed (the human path
		// only probes DNS inside `if result.Tunneled`). Already a failure.
		return "skipped", true
	}
	switch proxyengine.ClassifyDNS(result.DirectIP, result.ProxiedIP, dnsExit) {
	case proxyengine.DNSLeak:
		return "leak", true
	case proxyengine.DNSTunneled:
		return "tunneled", false
	case proxyengine.DNSInconclusive:
		return "inconclusive", false
	default:
		// Fail safe: an unmodelled future verdict is advisory, never a green
		// "tunneled" claim (this is a never-false-green security verdict).
		return "inconclusive", false
	}
}

// tunnelReport is ws proxy test's report (phase-5 §3.6): the two exit IPs,
// whether they differ, the probe's latency and the UDP/DNS leg, with the
// run's verdict as its caption. The UDP/DNS state comes from testDNSVerdict,
// the decision the JSON and the exit code follow, so the screen cannot read
// greener than either.
func tunnelReport(r proxyengine.ProbeResult, dnsExit string) output.KV {
	tunneled := output.StateFact("Tunneled", output.StateFail, "no")
	caption := "Tunnel NOT active — direct and proxied exit IPs are the same"
	if r.Tunneled {
		tunneled = output.StateFact("Tunneled", output.StateOK, "yes")
		caption = "Tunnel active — exit IPs differ"
	}
	var dns output.Fact
	switch verdict, _ := testDNSVerdict(r, dnsExit); verdict {
	case "skipped":
		dns = output.StateFact("UDP/DNS", output.StateIdle, "not probed")
	case "leak":
		dns = output.StateFact("UDP/DNS", output.StateFail, fmt.Sprintf("leak (exit %s is the direct IP)", dnsExit))
		caption = fmt.Sprintf("UDP/DNS LEAK -- resolver saw your real IP %s (untunnelled)", dnsExit)
	case "tunneled":
		dns = output.StateFact("UDP/DNS", output.StateOK, fmt.Sprintf("tunnelled (exit %s)", dnsExit))
	default:
		dns = output.StateFact("UDP/DNS", output.StateUnknown, "inconclusive")
	}
	return output.KV{Title: "Tunnel", Pairs: []output.Fact{
		{K: "Direct IP", V: r.DirectIP},
		{K: "Proxied IP", V: r.ProxiedIP},
		tunneled,
		{K: "Latency", V: r.Latency.Truncate(time.Millisecond).String()},
		dns,
	}, Caption: caption}
}

// proxyCheckReport is ws proxy check's report: one line per prerequisite, in
// ProxyCheck's order — ok, failed, or unknown for a check the daemon was not
// there to answer — closed by the count of what it rendered.
func proxyCheckReport(results []docker.CheckResult) output.Checks {
	items := make([]output.Check, 0, len(results))
	for _, r := range results {
		st := output.StateFail
		switch {
		case r.Skipped:
			st = output.StateUnknown
		case r.Passed:
			st = output.StateOK
		}
		items = append(items, output.Check{Name: r.Name, State: st})
	}
	return output.Checks{Title: "Proxy prerequisites", Items: items, Caption: checksCaption(items)}
}

// proxyStatusReport is ws proxy status's report: the Proxy block, its state
// and health carrying their mark and word, and — when a workspace is
// connected or the route scan failed — a Workspaces block with one route
// verdict per workspace, closed by the protection summary.
func proxyStatusReport(st docker.Status, cfg config.Config, prot []docker.RouteProtection, perr error) []output.KV {
	state := output.StateFact("State", output.StateIdle, "stopped")
	if st.Running {
		state = output.StateFact("State", output.StateOK, "running")
	}
	pairs := []output.Fact{state}
	if st.Health != "" {
		hs := output.StateUnknown
		switch st.Health {
		case "healthy":
			hs = output.StateOK
		case "unhealthy":
			hs = output.StateFail
		case "starting":
			hs = output.StateBusy
		}
		pairs = append(pairs, output.StateFact("Health", hs, st.Health))
	}
	if st.Uptime != "" {
		pairs = append(pairs, output.Fact{K: "Uptime", V: st.Uptime})
	}
	if st.Image != "" {
		pairs = append(pairs, output.Fact{K: "Image", V: st.Image})
	}
	pairs = append(pairs, output.Fact{K: "Network", V: fmt.Sprintf("%s (%s)", cfg.ProxyNetwork, cfg.ProxyIP)})
	blocks := []output.KV{{Title: "Proxy", Pairs: pairs}}

	switch {
	case perr != nil:
		blocks = append(blocks, output.KV{
			Title:   "Workspaces",
			Pairs:   []output.Fact{output.StateFact("Route protection", output.StateUnknown, "")},
			Caption: "protection scan failed: " + perr.Error() + " (workspace protection UNKNOWN)",
		})
	case len(prot) > 0:
		ws := make([]output.Fact, 0, len(prot))
		for _, p := range prot {
			switch p.Verdict {
			case docker.RouteProtected:
				ws = append(ws, output.StateFact(p.Name, output.StateOK, "protected"))
			case docker.RouteUnprotected:
				ws = append(ws, output.StateFact(p.Name, output.StateFail, "unprotected: "+p.Detail))
			default:
				ws = append(ws, output.StateFact(p.Name, output.StateUnknown, "unknown: "+p.Detail))
			}
		}
		summary, _ := protectionSummary(prot)
		blocks = append(blocks, output.KV{Title: "Workspaces", Pairs: ws, Caption: summary})
	}
	return blocks
}
