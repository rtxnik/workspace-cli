package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rtxnik/workspace-cli/internal/config"
)

// TestCreateRemovesWhatItCreated: a step of Create that fails after the
// workspace directory was made removes the directory again and returns the
// step's error unchanged; a directory that was there before is left alone.
func TestCreateRemovesWhatItCreated(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{
		WorkspacesDir: filepath.Join(root, "workspaces"),
		ProfilesDir:   filepath.Join(root, "profiles"),
		SharedDir:     filepath.Join(root, "shared"),
	}
	// The profile has its devcontainer.json and no Dockerfile: the second
	// copy fails, after the directory and the first file are made.
	if err := os.MkdirAll(filepath.Join(cfg.ProfilesDir, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.ProfilesDir, "go", "devcontainer.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Create(context.Background(), cfg, "api", "go", config.EgressNone)
	if err == nil || !strings.HasPrefix(err.Error(), "copy Dockerfile: ") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Create returned %v; want the failed copy's error, unchanged", err)
	}
	if _, statErr := os.Lstat(filepath.Join(cfg.WorkspacesDir, "api")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the workspace directory a failed Create made is still there: %v", statErr)
	}

	kept := filepath.Join(cfg.WorkspacesDir, "web", "notes.md")
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Create(context.Background(), cfg, "web", "go", config.EgressNone); err == nil {
		t.Fatal("Create succeeded without a Dockerfile")
	}
	if _, statErr := os.Stat(kept); statErr != nil {
		t.Errorf("a failed Create removed a workspace directory it did not make: %v", statErr)
	}

	if err := os.WriteFile(filepath.Join(cfg.ProfilesDir, "go", "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Create(context.Background(), cfg, "api", "go", config.EgressNone); err != nil {
		t.Fatalf("Create after the failure: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cfg.WorkspacesDir, "api", ".devcontainer", "Dockerfile")); statErr != nil {
		t.Errorf("a successful Create left no Dockerfile: %v", statErr)
	}
}

// TestCreateRefusesADirectoryItDidNotMake: a workspace directory that is
// already there when Create makes it — another ws new made it a moment
// earlier — is refused, written nothing into, and left as it is. Create's
// cleanup removes only a directory this call made.
func TestCreateRefusesADirectoryItDidNotMake(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{
		WorkspacesDir: filepath.Join(root, "workspaces"),
		ProfilesDir:   filepath.Join(root, "profiles"),
		SharedDir:     filepath.Join(root, "shared"),
	}
	for _, f := range []string{"devcontainer.json", "Dockerfile"} {
		if err := os.MkdirAll(filepath.Join(cfg.ProfilesDir, "go"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfg.ProfilesDir, "go", f), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	theirs := filepath.Join(cfg.WorkspacesDir, "api", ".devcontainer", "devcontainer.json")
	if err := os.MkdirAll(filepath.Dir(theirs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(theirs, []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Create(context.Background(), cfg, "api", "go", config.EgressNone)
	if err == nil || !errors.Is(err, os.ErrExist) {
		t.Fatalf("Create into a directory it did not make returned %v; want an error that is os.ErrExist", err)
	}
	if b, readErr := os.ReadFile(theirs); readErr != nil || string(b) != "theirs\n" {
		t.Errorf("the other call's devcontainer.json is %q, %v; want it as it was", b, readErr)
	}
	if _, statErr := os.Lstat(filepath.Join(cfg.WorkspacesDir, "api", ".devcontainer", "Dockerfile")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("Create wrote into a directory it did not make: %v", statErr)
	}
}

// TestExistsSeesAnEntryItCannotFollow: a workspace entry that is there but
// does not resolve — a symlink to nothing — exists, so ws delete removes it
// and ws new refuses it with the remedy that works.
func TestExistsSeesAnEntryItCannotFollow(t *testing.T) {
	cfg := config.Config{WorkspacesDir: t.TempDir()}
	if err := os.Symlink(filepath.Join(cfg.WorkspacesDir, "nowhere"), filepath.Join(cfg.WorkspacesDir, "api")); err != nil {
		t.Fatal(err)
	}
	if !Exists(cfg, "api") {
		t.Error("Exists is false for a dangling symlink in the workspaces directory")
	}
	if Exists(cfg, "web") {
		t.Error("Exists is true for a workspace that is not there")
	}
}

func TestStripJSONCComments(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			"no comments",
			`{"key": "value"}`,
			`{"key": "value"}`,
		},
		{
			"single-line comment",
			"// comment\n{\"key\": \"value\"}",
			"\n{\"key\": \"value\"}",
		},
		{
			"inline comment",
			"{\"key\": \"value\"} // trailing",
			"{\"key\": \"value\"} ",
		},
		{
			"url in string preserved",
			`{"url": "https://example.com"}`,
			`{"url": "https://example.com"}`,
		},
		{
			"multiple comments",
			"// first\n{\"a\": 1}\n// second\n",
			"\n{\"a\": 1}\n\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := stripJSONCComments(tt.input)
			if err != nil {
				t.Fatalf("stripJSONCComments(%q) unexpected error: %v", tt.input, err)
			}
			if got != tt.expected {
				t.Errorf("stripJSONCComments(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

func TestParseDevpodStatus(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			"running",
			"18:33:52 info Workspace 'dotfiles' is 'Running'",
			"Running",
		},
		{
			"stopped",
			"18:33:52 info Workspace 'test-ws' is 'Stopped'",
			"Stopped",
		},
		{
			"multiline",
			"some noise\n18:33:52 info Workspace 'app' is 'Busy'\nmore noise\n",
			"Busy",
		},
		{
			"no status",
			"some random output",
			"",
		},
		{
			"empty",
			"",
			"",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseDevpodStatus(tt.input)
			if got != tt.expected {
				t.Errorf("parseDevpodStatus(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}

// TestPatchProxyNetworkAtomicRewrite pins patchProxyNetwork's observable
// contract: devcontainer.json is rewritten in place as valid JSON with the
// isolated runArgs and readiness added, the original postStartCommand is
// preserved, no temp file is left behind,
// and the file stays a regular 0644 file.
func TestPatchProxyNetworkAtomicRewrite(t *testing.T) {
	dir := t.TempDir()
	dcPath := filepath.Join(dir, "devcontainer.json")
	seed := "// JSONC comment must survive the strip+parse round trip\n" +
		"{\n\t\"image\": \"example\",\n\t\"runArgs\": [\"--hostname=dev\"],\n\t\"postStartCommand\": \"echo hi\"\n}"
	if err := os.WriteFile(dcPath, []byte(seed), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}

	configured, err := readDevcontainer(dcPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := patchDevcontainer(configured, config.EgressPrimary, false); err != nil {
		t.Fatal(err)
	}
	if err := writeDevcontainer(dcPath, configured); err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(dcPath)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("devcontainer.json mode = %s, want regular file", info.Mode())
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("perm = %o, want 644", info.Mode().Perm())
	}

	data, err := os.ReadFile(dcPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var dc map[string]any
	if err := json.Unmarshal(data, &dc); err != nil {
		t.Fatalf("rewritten devcontainer.json is not valid JSON: %v", err)
	}
	runArgs, _ := dc["runArgs"].([]any)
	joined := fmt.Sprintf("%v", runArgs)
	if !strings.Contains(joined, "--network=ws-proxy") || !strings.Contains(joined, "--cap-add=NET_ADMIN") {
		t.Errorf("runArgs missing network patch: %v", runArgs)
	}
	if dc["postStartCommand"] != "echo hi" || dc["postCreateCommand"] != "bash .devcontainer/network-ready.sh primary" {
		t.Fatalf("unexpected lifecycle commands: %v", dc)
	}

	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("dir has %d entries, want 1 (temp remnant?): %v", len(entries), entries)
	}
}

func TestStartupRequiresLocalManifest(t *testing.T) {
	cfg := config.Config{WorkspacesDir: t.TempDir()}
	if endpoint, err := Startup(t.Context(), cfg, "external"); err != nil || endpoint != "" {
		t.Fatalf("external workspace: %q, %v", endpoint, err)
	}
	if err := os.Mkdir(filepath.Join(cfg.WorkspacesDir, "incomplete"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Startup(t.Context(), cfg, "incomplete"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("incomplete local workspace: %v", err)
	}
}

func TestPublishWorkspacePreservesExistingEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	staged, target := filepath.Join(dir, "staged"), filepath.Join(dir, "winner")
	for _, path := range []string{staged, target} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := publishWorkspace(staged, target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("publish over existing directory: %v", err)
	}
}

func TestInvalidJSONCTokensStayInvalid(t *testing.T) {
	for _, input := range []string{"[80/* note */80]", "[1,,2]", "[1,,]", "[,]", "{,}"} {
		clean, err := stripJSONCComments(input)
		if err == nil && json.Valid([]byte(clean)) {
			t.Errorf("accepted malformed %q as %q", input, clean)
		}
	}
}

func TestCreatePublishesOnlyAfterCopy(t *testing.T) {
	root := t.TempDir()
	cfg := config.Config{WorkspacesDir: filepath.Join(root, "workspaces"), ProfilesDir: root}
	profile := filepath.Join(root, "profile")
	if err := os.Mkdir(profile, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "devcontainer.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(profile, "Dockerfile")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Create(t.Context(), cfg, "example", "profile", config.EgressNone) }()
	// Opening the writer synchronizes with Create copying the Dockerfile.
	writer := make(chan *os.File, 1)
	go func() {
		f, _ := os.OpenFile(fifo, os.O_WRONLY, 0)
		writer <- f
	}()
	select {
	case err := <-done:
		t.Fatalf("Create returned before copy: %v", err)
	case file := <-writer:
		if file == nil {
			t.Fatal("could not open the Dockerfile fixture")
		}
		visible := Exists(cfg, "example")
		_ = file.Close()
		if err := <-done; err != nil || visible || !Exists(cfg, "example") {
			t.Fatalf("visible during copy: %t, Create: %v", visible, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Create never reached the Dockerfile")
	}
}
