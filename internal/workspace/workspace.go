package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/rtxnik/workspace-cli/internal/procx"
)

type Info struct {
	Name    string
	Status  string
	Profile string
	Proxy   bool
}

// Exists reports whether the workspaces directory holds an entry of that
// name — one that does not resolve, such as a dangling symlink, included, so
// that ws delete removes it and ws new refuses it.
func Exists(cfg config.Config, name string) bool {
	_, err := os.Lstat(filepath.Join(cfg.WorkspacesDir, name))
	return err == nil
}

// Resolve is the error of following a workspace's entry: nil when it leads
// to something, the os.Stat error when it does not — a dangling symlink, an
// entry that cannot be read.
func Resolve(cfg config.Config, name string) error {
	_, err := os.Stat(filepath.Join(cfg.WorkspacesDir, name))
	return err
}

// Create sets up a new workspace directory with devcontainer config.
//
// The workspace directory is made with Mkdir, so a directory that is already
// there — another ws new made it since the caller checked — is refused with
// an error that is os.ErrExist, and nothing is written into it. A directory
// this call made is removed again when a later step fails, so a failed ws new
// leaves nothing behind that the next ws new would refuse as existing. The
// error returned does not change.
func Create(ctx context.Context, cfg config.Config, name, profile string, mode config.EgressMode) (err error) {
	wsDir := filepath.Join(cfg.WorkspacesDir, name)
	dcDir := filepath.Join(wsDir, ".devcontainer")
	profileDir := filepath.Join(cfg.ProfilesDir, profile)
	if Exists(cfg, name) {
		return &os.PathError{Op: "mkdir", Path: wsDir, Err: os.ErrExist}
	}

	desktop, err := desktopRequested()
	if err != nil {
		return err
	}
	patch := mode != config.EgressNone || desktop
	profilePath := filepath.Join(profileDir, "devcontainer.json")
	dc, err := readDevcontainer(profilePath)
	if err != nil {
		return fmt.Errorf("copy devcontainer.json: %w", err)
	}
	if patch {
		if err := patchDevcontainer(dc, mode, desktop); err != nil {
			return err
		}
	}
	var target string
	if desktop {
		target, err = desktopReady(ctx)
		if err != nil {
			return err
		}
	}
	if mode != config.EgressNone {
		if _, err := stackReady(ctx, cfg, mode, target); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(filepath.Dir(wsDir), 0o755); err != nil {
		return fmt.Errorf("create workspace dir: %w", err)
	}
	if err := os.Mkdir(wsDir, 0o755); err != nil {
		return fmt.Errorf("create workspace dir: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(wsDir)
		}
	}()

	if err := os.Mkdir(dcDir, 0o755); err != nil {
		return fmt.Errorf("create workspace dir: %w", err)
	}

	filesToCopy := []string{"devcontainer.json", "Dockerfile"}
	for _, f := range filesToCopy {
		src := filepath.Join(profileDir, f)
		dst := filepath.Join(dcDir, f)
		if err := copyFile(src, dst); err != nil {
			return fmt.Errorf("copy %s: %w", f, err)
		}
	}

	// Copy mise.toml if present in profile.
	miseSrc := filepath.Join(profileDir, "mise.toml")
	if _, err := os.Stat(miseSrc); err == nil {
		if err := copyFile(miseSrc, filepath.Join(dcDir, "mise.toml")); err != nil {
			return fmt.Errorf("copy mise.toml: %w", err)
		}
	}

	// Copy the shared setup script if available. Profiles referring to it
	// must stop here if the installed dotfiles do not provide it.
	postCreate := filepath.Join(cfg.SharedDir, "post-create.sh")
	refs, _ := json.Marshal(dc["postCreateCommand"])
	if strings.Contains(string(refs), ".devcontainer/post-create.sh") {
		data, err := os.ReadFile(postCreate)
		if err != nil {
			return fmt.Errorf("read required post-create.sh: %w", err)
		}
		if !strings.Contains(string(data), setupContract+"\n") {
			return errors.New("shared post-create.sh is incompatible; install matching dotfiles")
		}
		if err := os.WriteFile(filepath.Join(dcDir, "post-create.sh"), data, 0o644); err != nil {
			return fmt.Errorf("copy required post-create.sh: %w", err)
		}
		postAttach, err := withReadiness(dc["postAttachCommand"], "bash .devcontainer/post-create.sh --check")
		if err != nil {
			return fmt.Errorf("postAttachCommand: %w", err)
		}
		dc["postAttachCommand"] = postAttach
		patch = true
		if wait, _ := dc["waitFor"].(string); wait != "postStartCommand" && wait != "postAttachCommand" {
			dc["waitFor"] = "postCreateCommand"
			patch = true
		}
	} else if _, err := os.Stat(postCreate); err == nil {
		if err := copyFile(postCreate, filepath.Join(dcDir, "post-create.sh")); err != nil {
			return fmt.Errorf("copy post-create.sh: %w", err)
		}
	}
	if mode != config.EgressNone {
		if err := copyFile(filepath.Join(cfg.SharedDir, readinessFile), filepath.Join(dcDir, readinessFile)); err != nil {
			return fmt.Errorf("copy required network readiness asset: %w", err)
		}
	}
	if patch {
		if err := writeDevcontainer(filepath.Join(dcDir, "devcontainer.json"), dc); err != nil {
			return fmt.Errorf("write devcontainer: %w", err)
		}
	}

	return nil
}

// List returns info about all workspaces found in the workspaces directory.
func List(cfg config.Config) ([]Info, error) {
	entries, err := os.ReadDir(cfg.WorkspacesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read workspaces dir: %w", err)
	}

	statuses := devpodStatuses()

	var workspaces []Info
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		ws := Info{
			Name:    name,
			Status:  statuses[name],
			Profile: readProfile(cfg, name),
			Proxy:   hasProxyNetwork(cfg, name),
		}
		if ws.Status == "" {
			ws.Status = "NotCreated"
		}
		workspaces = append(workspaces, ws)
	}
	return workspaces, nil
}

// devpodStatuses queries devpod for workspace statuses.
func devpodStatuses() map[string]string {
	result := make(map[string]string)
	out, err := procx.Run(context.Background(), timeoutProbe, devpodBin, "list", "--output", "json")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			output.Warn("devpod not found in PATH, workspace statuses unavailable")
		} else {
			output.Warn(fmt.Sprintf("devpod list failed: %s", err))
		}
		return result
	}

	var items []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return result
	}
	for _, item := range items {
		out, err := procx.RunCombined(context.Background(), timeoutProbe, devpodBin, "status", item.ID)
		if err != nil {
			continue
		}
		result[item.ID] = parseDevpodStatus(string(out))
	}
	return result
}

// readProfile reads the WORKSPACE_PROFILE env var from devcontainer.json.
func readProfile(cfg config.Config, name string) string {
	dcPath := filepath.Join(cfg.WorkspacesDir, name, ".devcontainer", "devcontainer.json")
	data, err := os.ReadFile(dcPath)
	if err != nil {
		return ""
	}
	// Strip JSONC comments for parsing.
	cleaned, err := stripJSONCComments(string(data))
	if err != nil {
		return ""
	}
	var dc struct {
		ContainerEnv map[string]string `json:"containerEnv"`
	}
	if err := json.Unmarshal([]byte(cleaned), &dc); err != nil {
		return ""
	}
	return dc.ContainerEnv["WORKSPACE_PROFILE"]
}

// HasProxyNetwork reports whether the workspace has proxy networking enabled.
func HasProxyNetwork(cfg config.Config, name string) bool {
	return hasProxyNetwork(cfg, name)
}

// hasProxyNetwork checks if the workspace devcontainer.json has proxy network.
func hasProxyNetwork(cfg config.Config, name string) bool {
	dcPath := filepath.Join(cfg.WorkspacesDir, name, ".devcontainer", "devcontainer.json")
	dc, err := readDevcontainer(dcPath)
	if err != nil {
		return false
	}
	args, err := runArgsList(dc)
	return err == nil && modeFromNetwork(cfg, args) != config.EgressNone
}

// stripJSONCComments converts a JSONC document to strict JSON: it removes // and
// /* */ comments and elides a trailing comma before } or ], while preserving
// every byte inside a JSON string literal verbatim. String detection tracks the
// parity of the backslash run, so an escaped quote (\") and an escaped
// backslash pair (\\) are handled correctly. It returns an error for an
// unterminated block comment, so a malformed document is never silently
// rewritten into valid JSON.
func stripJSONCComments(s string) (string, error) {
	var b strings.Builder
	b.Grow(len(s))
	inString := false
	pendingComma := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			b.WriteByte(c)
			if c == '\\' { // emit the escaped byte verbatim; it cannot end the string
				if i+1 < len(s) {
					b.WriteByte(s[i+1])
					i++
				}
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			if pendingComma {
				b.WriteByte(',')
				pendingComma = false
			}
			b.WriteByte(c)
			inString = true
		case c == '/' && i+1 < len(s) && s[i+1] == '/':
			for i < len(s) && s[i] != '\n' {
				i++
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			i += 2
			for i+1 < len(s) && (s[i] != '*' || s[i+1] != '/') {
				i++
			}
			if i+1 >= len(s) {
				return "", fmt.Errorf("unterminated block comment")
			}
			i++ // consume the '*'; the loop's i++ consumes the '/'
		case c == ',':
			pendingComma = true // deferred; dropped if the next token closes a container
		case c == '}' || c == ']':
			pendingComma = false
			b.WriteByte(c)
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			b.WriteByte(c) // preserve whitespace; a pending comma stays pending
		default:
			if pendingComma {
				b.WriteByte(',')
				pendingComma = false
			}
			b.WriteByte(c)
		}
	}
	if pendingComma {
		// A comma still pending at end of input was NOT before a } or ]; write it
		// back so malformed input (e.g. `{"a":1},`) stays invalid JSON rather than
		// being silently rewritten into a valid document.
		b.WriteByte(',')
	}
	return b.String(), nil
}

// parseDevpodStatus extracts the status from devpod status output.
// Example input: "18:33:52 info Workspace 'dotfiles' is 'Running'"
func parseDevpodStatus(output string) string {
	for _, line := range strings.Split(output, "\n") {
		if i := strings.LastIndex(line, " is '"); i != -1 {
			rest := line[i+5:]
			if j := strings.Index(rest, "'"); j != -1 {
				return rest[:j]
			}
		}
	}
	return ""
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
