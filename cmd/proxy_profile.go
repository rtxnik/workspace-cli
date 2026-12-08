package cmd

import (
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"time"

	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/docker"
	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/rtxnik/workspace-cli/internal/xray"
	"github.com/spf13/cobra"
)

// Test seams for cmd-layer orchestration (D-10 partial-failure contract
// owner). Production wires to real implementations; tests override.
// These are INDEPENDENT of internal/xray's seams — both layers need their
// own seams because the TestManualRecoveryOnFailedSwitch tripwire (xray)
// and TestProfileUseRendersPartialFailureWithoutRollback tripwire (cmd)
// exercise different boundary conditions of the same D-10 contract.
var (
	verifyProxyReadyFn    = docker.VerifyProxyReadyForReload
	switchToFn            = xray.SwitchTo
	switchToSymlinkOnlyFn = xray.SwitchToSymlinkOnly
	proxyRestartFn        = docker.ProxyRestart
	loadConfigFn          = config.Load
	ensureMigratedFn      = xray.EnsureMigrated
)

// profileCmd is the depth-3 parent for `ws proxy profile *` per CONTEXT.md D-01.
//
// PersistentPreRunE (Plan 22-04 + D-07): every `ws proxy profile *` leaf
// invocation funnels through EnsureMigrated, which transparently migrates a
// legacy regular-file ~/.config/xray/config.json to the profiles/primary.json
// + symlink layout. When --no-migrate is set AND migration WOULD have
// triggered, EnsureMigrated errors out without mutating state (memory
// feedback_no_auto_state_mutation). Cobra short-circuits --help / completion
// before PersistentPreRunE, so help output remains available even on a host
// with no xray state.
//
// The hook sets SilenceUsage on its error path and nowhere else. Its refusal
// is a runtime error, which prints no usage lines. Set before the call, it
// would also make a runtime error of what cobra rejects after the hooks — a
// leaf's missing required flag — and that is an argument error.
var profileCmd = &cobra.Command{
	Use:         "profile",
	Short:       "Manage xray VLESS profiles",
	Long:        "Lifecycle management for named xray VLESS configurations.\nReplaces the legacy ad-hoc xray-switch shell wrapper.",
	Annotations: proxyAnnotation,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		// Guard against `ws proxy profile help <leaf>` — Cobra short-circuits
		// the `--help` flag path before PersistentPreRunE, but the explicit
		// `help` subcommand still walks the chain.
		if cmd.Name() == "help" {
			return nil
		}
		cfg := config.Load()
		noMigrate, _ := cmd.Flags().GetBool("no-migrate")
		if err := ensureMigratedFn(cfg, !noMigrate); err != nil {
			cmd.SilenceUsage = true
			return err
		}
		return nil
	},
}

var profileAddCmd = &cobra.Command{
	Use:         "add <name> <vless-uri>",
	Short:       "Add a new profile from a VLESS URI",
	Args:        cobra.ExactArgs(2),
	Annotations: proxyAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		force, _ := cmd.Flags().GetBool("force")
		if err := xray.AddProfile(cfg, args[0], args[1], force); err != nil {
			return err
		}
		output.Success(fmt.Sprintf("Profile %q added", args[0]))
		return nil
	},
}

var profileListCmd = &cobra.Command{
	Use:         "list",
	Short:       "List profiles in a table or JSON",
	Args:        cobra.NoArgs,
	Annotations: proxyAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		jsonFlag, _ := cmd.Flags().GetBool("json")
		reveal, _ := cmd.Flags().GetBool("reveal")

		// --reveal path: parse each profile exactly once via
		// ListProfilesDetailed (no N+1 re-parse) and expose ONLY the vless
		// UUID. hy2 auth/obfs are never surfaced by list — the raw superset
		// carries them, but neither the table nor the JSON row does (D-13:
		// dp.UUID is empty for hy2, and ProfileSummary omits every secret).
		var rows []proxyProfileRow
		if reveal {
			details, err := xray.ListProfilesDetailed(cfg)
			if err != nil {
				return err
			}
			if jsonFlag {
				type fullRow struct {
					xray.ProfileSummary
					UUIDFull string `json:"uuid_full,omitempty"`
				}
				full := make([]fullRow, 0, len(details))
				for _, dp := range details {
					full = append(full, fullRow{ProfileSummary: dp.Summary(), UUIDFull: dp.UUID})
				}
				return output.WriteJSON(cmd.OutOrStdout(), full)
			}
			for _, dp := range details {
				rows = append(rows, proxyProfileRow{dp.Active, dp.Name, dp.Transport, dp.Address, dp.Port, dp.SNI, dp.UUID})
			}
		} else {
			// Default (masked) path.
			profiles, err := xray.ListProfiles(cfg)
			if err != nil {
				return err
			}
			if jsonFlag {
				return output.WriteJSON(cmd.OutOrStdout(), profiles)
			}
			for _, p := range profiles {
				rows = append(rows, proxyProfileRow{p.Active, p.Name, p.Transport, p.Address, p.Port, p.SNI, p.UUIDMasked})
			}
		}

		s := output.Out()
		if len(rows) == 0 {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), output.Empty{Subject: "proxy profiles", Steps: []output.Remedy{
				{Label: "Initialize", Cmd: "ws proxy init <proxy-uri>"},
				{Label: "Add one", Cmd: "ws proxy profile add <name> <vless-uri>"},
			}}.Render(s))
			return err
		}
		t, err := proxyProfileTable(rows, reveal)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), t.Render(s))
		return err
	},
}

// proxyProfileRow is one row of ws proxy profile list: the masked UUID, or
// the whole one under --reveal.
type proxyProfileRow struct {
	active                bool
	name, transport, addr string
	port                  int
	sni, uuid             string
}

// proxyProfileTable is ws proxy profile list's table, ACTIVE, NAME,
// TRANSPORT, ADDRESS:PORT, SNI and UUID, with its caption. Under --reveal the
// whole UUID outranks every column but ACTIVE and NAME, and is shown whole
// or not at all: a cut UUID is useless. An address is joined to its port as
// a host and port are, so an IPv6 address is bracketed.
func proxyProfileTable(rows []proxyProfileRow, reveal bool) (output.Table, error) {
	transport := output.Col{Title: "TRANSPORT", Prio: 3, Min: 4, Atomic: true}
	address := output.Col{Title: "ADDRESS:PORT", Prio: 2, Min: 12, Trunc: output.TruncHead}
	sni := output.Col{Title: "SNI", Prio: 4, Min: 10, Trunc: output.TruncHead}
	uuid := output.Col{Title: "UUID", Prio: 5, Min: 8, Trunc: output.TruncTail}
	if reveal {
		uuid = output.Col{Title: "UUID", Prio: 2, Min: 36, Atomic: true}
		address.Prio, transport.Prio, sni.Prio = 3, 4, 5
	}
	t, err := output.NewTableBlock([]output.Col{
		{Title: "ACTIVE", Prio: 1, Min: 4, Atomic: true, Kind: output.ColState},
		{Title: "NAME", Prio: 1, Min: 8, Trunc: output.TruncMid},
		transport, address, sni, uuid,
	}, nil)
	if err != nil {
		return output.Table{}, err
	}
	active := ""
	for _, r := range rows {
		state := output.Mark(output.StateIdle, "no")
		if r.active {
			state, active = output.Mark(output.StateOK, "yes"), r.name
		}
		t.Rows = append(t.Rows, []output.Cell{state, output.Text(r.name), output.Text(r.transport),
			output.Text(net.JoinHostPort(r.addr, strconv.Itoa(r.port))), output.Text(r.sni), output.Text(r.uuid)})
	}
	t.Caption = countOf(len(rows), "profile", "profiles") + ", none active"
	if active != "" {
		t.Caption = countOf(len(rows), "profile", "profiles") + ", active " + active
	}
	return t, nil
}

var profileUseCmd = &cobra.Command{
	Use:   "use <name>",
	Short: "Switch active xray profile and reload proxy",
	Long: `Validate, atomically swap, and reload the proxy so the new profile takes effect immediately.

Use --no-reload to perform only the symlink swap (advanced — operator must run 'ws proxy restart' manually to apply).`,
	Args:        cobra.ExactArgs(1),
	Annotations: proxyAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := loadConfigFn()
		noReload, _ := cmd.Flags().GetBool("no-reload")

		// --no-reload path: swap only, no docker side-effects, no pre-flight.
		// Operator takes explicit ownership of the restart side-effect;
		// xray's own internal bind-mount check inside SwitchToSymlinkOnly
		// still defends against legacy single-file bind.
		if noReload {
			if legacyDatapathFixture(cmd, cfg) {
				if err := switchToSymlinkOnlyFn(cfg, args[0]); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(),
					"Switched to profile %q (proxy NOT reloaded — run 'ws proxy restart' to apply)\n", args[0])
			} else {
				if err := xray.SelectOfflineProfile(cfg, args[0]); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Switched to profile %q (offline Xray config only)\n", args[0])
			}
			return nil
		}

		if !legacyDatapathFixture(cmd, cfg) {
			return fmt.Errorf("use --no-reload to select an offline Xray profile; put its outbound and pins in the private primary egress profile, then run ws proxy update")
		}

		// Pre-flight (D-10 validation-before-mutation). If proxy is not
		// in a state where the post-swap restart will succeed, refuse to
		// swap the symlink so the operator never sees disk/runtime
		// divergence from a preventable cause.
		if err := verifyProxyReadyFn(cfg); err != nil {
			return fmt.Errorf("proxy not ready for reload: %w", err)
		}

		// Atomic swap + restart via xray.SwitchTo (which itself drives
		// Validate -> AtomicSwap -> Restart -> WaitForHealth and owns the
		// TestManualRecoveryOnFailedSwitch tripwire contract).
		//
		// D-10 partial-failure boundary: on error, xray.SwitchTo returns
		// the error that carries its Problem, the previous-profile name
		// wrapped into its message, and prints nothing (SwitchTo). The cmd
		// layer returns it as it is, for the root to print, and does NOT
		// auto-rollback the symlink. TestProfileUseRendersPartialFailureWithoutRollback
		// pins this contract.
		start := time.Now()
		if err := switchToFn(cfg, args[0]); err != nil {
			return err
		}

		_, _ = fmt.Fprintf(cmd.OutOrStdout(),
			"Switched to profile %q (proxy reloaded in %v)\n",
			args[0], time.Since(start).Truncate(time.Millisecond))
		return nil
	},
}

// profileRmConfirmFn asks before ws proxy profile rm removes a profile: the
// operator's answer, or the contract's error. A test seam, so that every
// outcome of the prompt is driven without a terminal.
var profileRmConfirmFn = output.ConfirmDestructive

var profileRmCmd = &cobra.Command{
	Use:         "rm <name>",
	Short:       "Remove a profile (refuses active)",
	Args:        cobra.ExactArgs(1),
	Annotations: proxyAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		name := args[0]
		// Every check that refuses the removal runs before the prompt, so
		// that the active profile or one that is not there is said, not
		// asked about.
		if err := xray.CheckRemovable(cfg, name); err != nil {
			return err
		}
		force, _ := cmd.Flags().GetBool("force")
		desc := fmt.Sprintf("Profile file %s will be deleted.", filepath.Join(cfg.XrayProfilesDir, name+".json"))
		ok, err := profileRmConfirmFn(force, fmt.Sprintf("Remove profile %q?", name), desc)
		if err != nil {
			return promptProblem(cmd, args, err, confirmNoTerminal, "force")
		}
		if !ok {
			output.Info("Aborted")
			return nil
		}
		if err := xray.RemoveProfile(cfg, name); err != nil {
			return err
		}
		output.Success(fmt.Sprintf("Profile %q removed", name))
		return nil
	},
}

var profileShowCmd = &cobra.Command{
	Use:         "show <name>",
	Short:       "Show profile (masked unless --reveal)",
	Args:        cobra.ExactArgs(1),
	Annotations: proxyAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		dp, err := xray.LoadProfile(cfg, args[0])
		if err != nil {
			return err
		}
		reveal, _ := cmd.Flags().GetBool("reveal")
		jsonFlag, _ := cmd.Flags().GetBool("json")

		if !reveal {
			dp.UUID = xray.MaskUUID(dp.UUID)
			dp.PublicKey = xray.MaskShort(dp.PublicKey)
			dp.ShortID = xray.MaskShort(dp.ShortID)
			dp.SpiderX = xray.MaskShort(dp.SpiderX)
			dp.Auth = xray.MaskShort(dp.Auth)
			dp.ObfsPassword = xray.MaskShort(dp.ObfsPassword)
			dp.PinSHA256 = xray.MaskShort(dp.PinSHA256)
		}

		if jsonFlag {
			return output.WriteJSON(cmd.OutOrStdout(), dp)
		}
		w := cmd.OutOrStdout()
		_, _ = fmt.Fprintf(w, "Name:       %s\n", dp.Name)
		if dp.Active {
			_, _ = fmt.Fprintln(w, "Active:     yes")
		} else {
			_, _ = fmt.Fprintln(w, "Active:     no")
		}
		if dp.Protocol != "" {
			_, _ = fmt.Fprintf(w, "Protocol:   %s\n", dp.Protocol)
		}
		_, _ = fmt.Fprintf(w, "Transport:  %s\n", dp.Transport)
		_, _ = fmt.Fprintf(w, "Address:    %s\n", dp.Address)
		_, _ = fmt.Fprintf(w, "Port:       %d\n", dp.Port)
		_, _ = fmt.Fprintf(w, "Security:   %s\n", dp.Security)
		if dp.SNI != "" {
			_, _ = fmt.Fprintf(w, "SNI:        %s\n", dp.SNI)
		}
		switch dp.Protocol {
		case "hysteria2":
			_, _ = fmt.Fprintf(w, "Auth:       %s\n", dp.Auth)
			if dp.Obfs != "" {
				_, _ = fmt.Fprintf(w, "Obfs:       %s\n", dp.Obfs)
				_, _ = fmt.Fprintf(w, "ObfsPass:   %s\n", dp.ObfsPassword)
			}
			if dp.PinSHA256 != "" {
				_, _ = fmt.Fprintf(w, "Pinned:     yes (%s)\n", dp.PinSHA256)
			} else {
				_, _ = fmt.Fprintln(w, "Pinned:     no")
			}
		default:
			_, _ = fmt.Fprintf(w, "UUID:       %s\n", dp.UUID)
			if dp.Security == "reality" {
				_, _ = fmt.Fprintf(w, "PublicKey:  %s\n", dp.PublicKey)
				_, _ = fmt.Fprintf(w, "ShortID:    %s\n", dp.ShortID)
				_, _ = fmt.Fprintf(w, "SpiderX:    %s\n", dp.SpiderX)
			}
		}
		return nil
	},
}

var profileCurrentCmd = &cobra.Command{
	Use:         "current",
	Short:       "Print the currently active profile",
	Args:        cobra.NoArgs,
	Annotations: proxyAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		name, err := xray.ReadActiveProfileName(cfg)
		if err != nil {
			return err
		}
		fmt.Println(name)
		return nil
	},
}

var profileRegenCmd = &cobra.Command{
	Use:         "regenerate <name>",
	Short:       "Refresh routing rules in <name> from the currently-active profile",
	Args:        cobra.ExactArgs(1),
	Annotations: proxyAnnotation,
	RunE: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		cfg := config.Load()
		if err := xray.RegenerateProfile(cfg, args[0]); err != nil {
			return err
		}
		return nil
	},
}

func init() {
	profileCmd.PersistentFlags().Bool("no-migrate", false, "Refuse auto-migration of legacy regular-file config.json; error out instead")

	// Plan 22-02: per-command flags. --reveal intentionally NOT persistent on
	// profileCmd (D-13 leak risk); declared per leaf that may emit credentials.
	profileAddCmd.Flags().Bool("force", false, "Overwrite existing profile of the same name")
	profileRmCmd.Flags().BoolP("force", "f", false, "Skip confirmation prompt")
	profileListCmd.Flags().Bool("json", false, "Emit JSON instead of an aligned table")
	profileListCmd.Flags().Bool("reveal", false, "Include cleartext UUID (default: masked)")
	profileShowCmd.Flags().Bool("json", false, "Emit JSON instead of key:value lines")
	profileShowCmd.Flags().Bool("reveal", false, "Include cleartext UUID/REALITY fields (default: masked)")
	profileUseCmd.Flags().Bool("no-reload", false,
		"Skip proxy restart after switching profile (advanced — operator must run 'ws proxy restart' manually to apply)")

	profileCmd.AddCommand(profileAddCmd)
	profileCmd.AddCommand(profileListCmd)
	profileCmd.AddCommand(profileUseCmd)
	profileCmd.AddCommand(profileRmCmd)
	profileCmd.AddCommand(profileShowCmd)
	profileCmd.AddCommand(profileCurrentCmd)
	profileCmd.AddCommand(profileRegenCmd)
}
