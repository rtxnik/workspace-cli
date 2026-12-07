package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/docker"
	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/spf13/cobra"
)

// The original output and prompt tests continue to cover the pinned single-bridge fixture.
func useLegacyProxyFixture(t *testing.T) {
	t.Helper()
	saved := legacyDatapathFixture
	t.Cleanup(func() { legacyDatapathFixture = saved })
	legacyDatapathFixture = func(*cobra.Command, config.Config) bool { return true }
}

func TestIsolatedProxyCommandDispatch(t *testing.T) {
	t.Setenv("CI", "")
	saved := manageEgress
	t.Cleanup(func() { manageEgress = saved; rootCmd.SetArgs(nil) })
	for _, tc := range []struct {
		action  docker.EgressAction
		mode    config.EgressMode
		version string
	}{
		{docker.EgressUp, config.EgressPrimary, ""},
		{docker.EgressUp, config.EgressResidential, ""},
		{docker.EgressRestart, config.EgressResidential, ""},
		{docker.EgressRecreate, config.EgressResidential, ""},
		{docker.EgressRebuild, config.EgressResidential, ""},
		{docker.EgressUpdate, config.EgressPrimary, "v26.2.6"},
		{docker.EgressUpdate, config.EgressResidential, ""},
		{docker.EgressRecover, config.EgressResidential, ""},
		{docker.EgressDown, config.EgressResidential, ""},
	} {
		t.Run(string(tc.action)+"-"+string(tc.mode), func(t *testing.T) {
			modeFlag := proxyCmd.PersistentFlags().Lookup("mode")
			leaf := findIn(t, rootCmd, "proxy", string(tc.action))
			forceFlag := leaf.Flags().Lookup("force")
			t.Cleanup(func() {
				_ = modeFlag.Value.Set("primary")
				modeFlag.Changed = false
				if forceFlag != nil {
					_ = forceFlag.Value.Set("false")
					forceFlag.Changed = false
				}
			})
			var calls int
			manageEgress = func(_ context.Context, _ config.Config, mode config.EgressMode,
				action docker.EgressAction, version string, _ *output.Log) error {
				calls++
				if mode != tc.mode || action != tc.action || version != tc.version {
					return errors.New("wrong isolated lifecycle dispatch")
				}
				return nil
			}
			args := []string{"proxy", string(tc.action)}
			if tc.version != "" {
				args = append(args, tc.version)
			}
			if tc.mode == config.EgressResidential {
				args = append(args, "--mode", string(tc.mode))
			}
			if forceFlag != nil {
				args = append(args, "--force")
			}
			rootCmd.SetArgs(args)
			if err := rootCmd.ExecuteContext(t.Context()); err != nil || calls != 1 {
				t.Fatalf("managed dispatch returned %v, calls %d", err, calls)
			}
		})
	}
}

func TestProxyFlagsAreMutuallyExclusive(t *testing.T) {
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		for _, name := range []string{"proxy", "proxy-residential"} {
			flag := newCmd.Flags().Lookup(name)
			_ = flag.Value.Set("false")
			flag.Changed = false
		}
	})
	t.Setenv("WORKSPACES_DIR", t.TempDir())
	rootCmd.SetArgs([]string{"new", "test", "go", "--proxy", "--proxy-residential"})
	if err := rootCmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "none of the others") {
		t.Fatalf("did not reject mutually exclusive flags before running new: %v", err)
	}
}

func TestManagedWorkspaceEntryPointsStopAtInvalidSavedNetwork(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WORKSPACES_DIR", dir)
	t.Setenv("PATH", t.TempDir()) // No DevPod or Docker executable can run.
	t.Cleanup(func() { rootCmd.SetArgs(nil) })
	path := filepath.Join(dir, "fixture", ".devcontainer")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "devcontainer.json"), []byte(`{
		"runArgs":["--network=ws-residential","--network=bridge"],
		"customizations":{"ws.egress.mode":"residential"}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"start", "restart", "code", "ssh"} {
		rootCmd.SetArgs([]string{command, "fixture"})
		if err := rootCmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "conflicting network") {
			t.Errorf("%s bypassed network preflight: %v", command, err)
		}
	}
	if err := os.WriteFile(filepath.Join(path, "devcontainer.json"), []byte(`{
		"runArgs":["--network=ws-residential"],
		"customizations":{"ws.egress.mode":"residential"},
		"dockerComposeFile":"compose.yml"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rootCmd.SetArgs([]string{"start", "fixture"})
	if err := rootCmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "dockerComposeFile") {
		t.Fatalf("accepted edited Compose workspace: %v", err)
	}
}
