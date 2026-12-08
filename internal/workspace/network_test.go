package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rtxnik/workspace-cli/internal/config"
)

func fixtureNetworking(t *testing.T) *[]config.EgressMode {
	t.Helper()
	savedStack, savedDesktop := stackReady, desktopReady
	t.Cleanup(func() { stackReady, desktopReady = savedStack, savedDesktop })
	var called []config.EgressMode
	stackReady = func(_ context.Context, _ config.Config, mode config.EgressMode, _ string) (string, error) {
		called = append(called, mode)
		return "unix:///fixture/docker.sock", nil
	}
	desktopReady = func(context.Context) (string, error) { return "unix:///fixture/docker.sock", nil }
	t.Setenv("WS_DOCKER_DESKTOP_SSH_AGENT", "")
	return &called
}

func TestAllDotfilesProfiles(t *testing.T) {
	profiles := os.Getenv("WS_TEST_WORKSPACE_PROFILES_DIR")
	if profiles == "" {
		source := t.TempDir()
		profiles = filepath.Join(source, "profiles")
		for name, content := range map[string]string{
			"profiles/default/devcontainer.json": `{"postCreateCommand":"bash .devcontainer/post-create.sh","postStartCommand":"true"}`,
			"profiles/default/Dockerfile":        "FROM scratch\n",
			"shared/network-ready.sh":            "exit 0\n",
			"shared/post-create.sh":              setupContract + "\nexit 0\n",
		} {
			path := filepath.Join(source, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	candidates, err := filepath.Glob(filepath.Join(profiles, "*", "devcontainer.json"))
	if err != nil || len(candidates) == 0 {
		t.Fatalf("no dotfiles workspace profiles: %v", err)
	}
	calls := fixtureNetworking(t)
	cfg := config.Config{WorkspacesDir: t.TempDir(), ProfilesDir: profiles, SharedDir: filepath.Join(profiles, "..", "shared")}
	for _, candidate := range candidates {
		profile := filepath.Base(filepath.Dir(candidate))
		for _, mode := range []config.EgressMode{config.EgressNone, config.EgressPrimary, config.EgressResidential} {
			for _, desktop := range []string{"0", "1"} {
				name := profile + "-" + string(mode) + desktop
				t.Run(name, func(t *testing.T) {
					t.Setenv("WS_DOCKER_DESKTOP_SSH_AGENT", desktop)
					before := len(*calls)
					if err := Create(t.Context(), cfg, name, profile, mode); err != nil {
						t.Fatal(err)
					}
					dir := filepath.Join(cfg.WorkspacesDir, name, ".devcontainer")
					dc, err := readDevcontainer(filepath.Join(dir, "devcontainer.json"))
					if err != nil {
						t.Fatal(err)
					}
					mounts, _ := dc["mounts"].([]any)
					var desktopMounts int
					for _, item := range mounts {
						if item == desktopMount {
							desktopMounts++
						}
					}
					if (desktop == "1" && desktopMounts != 1) || (desktop == "0" && mountPresent(dc, desktopSocket)) {
						t.Fatalf("bad mounts %v", mounts)
					}
					if env, _ := dc["containerEnv"].(map[string]any); env["SSH_AUTH_SOCK"] != nil {
						t.Fatal("overrides SSH_AUTH_SOCK")
					}
					original, _ := readDevcontainer(candidate)
					if !reflect.DeepEqual(original["postStartCommand"], dc["postStartCommand"]) {
						t.Fatal("postStart changed")
					}
					args, err := runArgsList(dc)
					if err != nil {
						t.Fatal(err)
					}
					if mode == config.EgressNone {
						if HasProxyNetwork(cfg, name) || len(*calls) != before || len(configuredNetworks(args)) != 0 {
							t.Fatal("ordinary workspace got proxy networking")
						}
					} else {
						if !slices.Equal(configuredNetworks(args), []string{mode.Stack().ClientNetwork}) ||
							!slices.Equal((*calls)[before:], []config.EgressMode{mode}) {
							t.Fatalf("wrong mode: args %v calls %v", args, *calls)
						}
						if _, err := os.Stat(filepath.Join(dir, readinessFile)); err != nil {
							t.Fatal(err)
						}
						endpoint, err := Startup(t.Context(), cfg, name)
						if err != nil || endpoint != "unix:///fixture/docker.sock" {
							t.Fatalf("startup = %q, %v", endpoint, err)
						}
					}
				})
			}
		}
	}
}

func TestProtectedHooksAndConflicts(t *testing.T) {
	for _, dc := range []map[string]any{
		{"dockerComposeFile": "compose.yml"},
		{"runArgs": []any{"--net", "bridge"}},
		{"runArgs": []any{"--network=ws-proxy"}},
		{"runArgs": []any{"--dns=127.0.0.11"}},
		{"mounts": []any{"type=bind,source=/var/run/docker.sock,target=/var/run/docker.sock"}},
	} {
		if err := patchDevcontainer(dc, config.EgressResidential, false); err == nil {
			t.Fatalf("accepted conflict %v", dc)
		}
	}
	dc := map[string]any{
		"onCreateCommand":      "printf 'first'",
		"updateContentCommand": []any{"printf", "%s", "literal $x 'quote'"},
		"postCreateCommand":    map[string]any{"a": "echo a", "b": []any{"printf", "%s", "b"}},
		"postStartCommand":     []any{"printf", "%s", "untouched"},
	}
	if err := patchDevcontainer(dc, config.EgressResidential, false); err != nil {
		t.Fatal(err)
	}
	wait := "bash .devcontainer/network-ready.sh residential"
	if !strings.HasPrefix(dc["onCreateCommand"].(string), wait+" &&") {
		t.Fatal(dc["onCreateCommand"])
	}
	for _, item := range dc["postCreateCommand"].(map[string]any) {
		if !strings.Contains(strings.Join(strings.Fields(toString(item)), " "), wait) {
			t.Fatalf("missing readiness: %v", item)
		}
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".devcontainer"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, ".devcontainer", readinessFile)
	args := dc["updateContentCommand"].([]any)
	argv := make([]string, len(args))
	for i, arg := range args {
		argv[i] = arg.(string)
	}
	for _, tc := range []struct {
		body, expected string
		fail           bool
	}{
		{"exit 1", "", true}, {"exit 0", "literal $x 'quote'", false},
	} {
		if err := os.WriteFile(file, []byte(tc.body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if (err != nil) != tc.fail || string(out) != tc.expected {
			t.Fatalf("hook = %q %v", out, err)
		}
	}
}

func toString(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case []any:
		var out []string
		for _, arg := range value {
			out = append(out, arg.(string))
		}
		return strings.Join(out, " ")
	default:
		return ""
	}
}

func TestDesktopAndProxyPreflightBeforeWorkspaceWrite(t *testing.T) {
	fixtureNetworking(t)
	t.Setenv("WS_DOCKER_DESKTOP_SSH_AGENT", "1")
	root := t.TempDir()
	profile := filepath.Join(root, "default")
	if err := os.Mkdir(profile, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "devcontainer.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{ProfilesDir: root, WorkspacesDir: filepath.Join(root, "uncreated")}
	desktopReady = func(context.Context) (string, error) { return "", errors.New("not Docker Desktop") }
	if err := Create(t.Context(), cfg, "example", "default", config.EgressNone); err == nil || !strings.Contains(err.Error(), "not Docker Desktop") {
		t.Fatalf("wrong Desktop preflight: %v", err)
	}
	t.Setenv("WS_DOCKER_DESKTOP_SSH_AGENT", "0")
	stackReady = func(context.Context, config.Config, config.EgressMode, string) (string, error) {
		return "", errors.New("guard missing")
	}
	if err := Create(t.Context(), cfg, "example", "default", config.EgressResidential); err == nil || !strings.Contains(err.Error(), "guard missing") {
		t.Fatalf("wrong stack preflight: %v", err)
	}
	if _, err := os.Stat(cfg.WorkspacesDir); !os.IsNotExist(err) {
		t.Fatal("preflight touched workspace directory")
	}
}
