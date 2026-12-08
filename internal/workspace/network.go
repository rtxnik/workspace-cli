package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/docker"
	"github.com/rtxnik/workspace-cli/internal/fsutil"
)

const (
	desktopSocket = "/run/host-services/ssh-auth.sock"
	desktopMount  = "source=" + desktopSocket + ",target=" + desktopSocket + ",type=bind,readonly"
	readinessFile = "network-ready.sh"
	networkMarker = "ws.egress.mode"
	setupContract = "# ws-post-create-contract: 1"
)

var protectedSysctls = []string{
	"net.ipv4.ip_forward=0", "net.ipv6.conf.all.disable_ipv6=1", "net.ipv6.conf.default.disable_ipv6=1",
}

var (
	stackReady   = docker.StackReady
	desktopReady = docker.CheckDesktopSSHAgent
)

func desktopRequested() (bool, error) {
	switch os.Getenv("WS_DOCKER_DESKTOP_SSH_AGENT") {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errors.New("WS_DOCKER_DESKTOP_SSH_AGENT must be 0 or 1")
	}
}

func readDevcontainer(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	clean, err := stripJSONCComments(string(data))
	if err != nil {
		return nil, err
	}
	var dc map[string]any
	if err := json.Unmarshal([]byte(clean), &dc); err != nil {
		return nil, err
	}
	if dc == nil {
		return nil, errors.New("devcontainer configuration must be an object")
	}
	return dc, nil
}

func runArgsList(dc map[string]any) ([]string, error) {
	if dc["runArgs"] == nil {
		return nil, nil
	}
	raw, ok := dc["runArgs"].([]any)
	if !ok {
		return nil, errors.New("profile runArgs must be an array of strings")
	}
	args := make([]string, 0, len(raw))
	for _, v := range raw {
		arg, ok := v.(string)
		if !ok {
			return nil, errors.New("profile runArgs must contain strings")
		}
		args = append(args, arg)
	}
	return args, nil
}

func configuredNetworks(args []string) []string {
	var networks []string
	for i := 0; i < len(args); i++ {
		flag, value, cut := strings.Cut(args[i], "=")
		if flag != "--network" && flag != "--net" {
			continue
		}
		if !cut && i+1 < len(args) {
			i++
			value = args[i]
		}
		networks = append(networks, value)
	}
	return networks
}

func modeFromNetwork(cfg config.Config, args []string) config.EgressMode {
	for _, name := range configuredNetworks(args) {
		switch {
		case name == config.EgressResidential.Stack().ClientNetwork:
			return config.EgressResidential
		case name == config.EgressPrimary.Stack().ClientNetwork, name == cfg.ProxyNetwork && name != "", name == "container:"+config.EgressPrimary.Stack().Proxy,
			cfg.ProxyContainer != "" && name == "container:"+cfg.ProxyContainer:
			return config.EgressPrimary
		}
	}
	return config.EgressNone
}

func mountPresent(dc map[string]any, path string) bool {
	// The spec allows both strings and objects in mounts.
	encoded, _ := json.Marshal(dc["mounts"])
	return strings.Contains(string(encoded), path)
}

func validateProtectedProfile(dc map[string]any, args []string) error {
	for _, key := range []string{"networkMode", "network_mode", "dockerComposeFile", "service"} {
		if _, ok := dc[key]; ok {
			return fmt.Errorf("protected networking does not support profile field %s; use a single-container profile", key)
		}
	}
	for _, arg := range args {
		flag, value, _ := strings.Cut(arg, "=")
		switch flag {
		case "--dns", "--dns-opt", "--dns-option", "--dns-search", "--pid", "--ipc", "--privileged", "--device":
			return fmt.Errorf("protected networking conflicts with profile runArgs flag %s", flag)
		case "--sysctl":
			if value == "" || ((strings.Contains(value, "disable_ipv6") || strings.Contains(value, "ip_forward")) &&
				!slices.Contains(protectedSysctls, value)) {
				return errors.New("protected networking manages IPv6 and IPv4 forwarding sysctls")
			}
		case "--mount", "--volume", "-v":
			return fmt.Errorf("use devcontainer mounts instead of protected profile runArgs flag %s", flag)
		}
	}
	if privileged, _ := dc["privileged"].(bool); privileged {
		return errors.New("protected networking cannot use a privileged devcontainer configuration")
	}
	if mountPresent(dc, "docker.sock") {
		return errors.New("protected networking cannot mount a Docker daemon socket into a workspace")
	}
	return nil
}

func writeDevcontainer(path string, dc map[string]any) error {
	data, err := json.MarshalIndent(dc, "", "\t")
	if err != nil {
		return err
	}
	return fsutil.WriteFile(path, append(data, '\n'), 0o644)
}

func patchDevcontainer(dc map[string]any, mode config.EgressMode, desktop bool) error {
	args, err := runArgsList(dc)
	if err != nil {
		return err
	}
	if mode != config.EgressNone {
		if len(configuredNetworks(args)) != 0 {
			return errors.New("profile already specifies a network; protected networking requires its own isolated network")
		}
		if err := validateProtectedProfile(dc, args); err != nil {
			return err
		}
		stack := mode.Stack()
		args = append(args, "--network="+stack.ClientNetwork, "--cap-add=NET_ADMIN")
		for _, name := range protectedSysctls {
			arg := "--sysctl=" + name
			if !slices.Contains(args, arg) {
				args = append(args, arg)
			}
		}
		dc["runArgs"] = args
		labels := make(map[string]any)
		if v, ok := dc["customizations"].(map[string]any); ok {
			labels = v
		}
		labels[networkMarker] = string(mode)
		dc["customizations"] = labels
		for _, phase := range []string{"onCreateCommand", "updateContentCommand", "postCreateCommand"} {
			if dc[phase] == nil && phase != "postCreateCommand" {
				continue
			}
			wrapped, err := withReadiness(dc[phase], "bash .devcontainer/"+readinessFile+" "+string(mode))
			if err != nil {
				return fmt.Errorf("%s: %w", phase, err)
			}
			dc[phase] = wrapped
		}
	}
	if desktop {
		if mountPresent(dc, desktopSocket) {
			return errors.New("profile already specifies the Docker Desktop SSH socket mount")
		}
		mounts, ok := dc["mounts"].([]any)
		if !ok && dc["mounts"] != nil {
			return errors.New("profile mounts must be an array")
		}
		dc["mounts"] = append(mounts, desktopMount)
	}
	return nil
}

func withReadiness(command any, wait string) (any, error) {
	switch value := command.(type) {
	case nil:
		return wait, nil
	case string:
		if value == "" {
			return wait, nil
		}
		return wait + " && ( " + value + "\n)", nil
	case []any:
		args := []any{"bash", "-c", wait + " && exec \"$@\"", "ws-network-ready"}
		for _, arg := range value {
			if _, ok := arg.(string); !ok {
				return nil, errors.New("hook argv must contain strings")
			}
		}
		return append(args, value...), nil
	case map[string]any:
		if len(value) == 0 {
			return wait, nil
		}
		result := make(map[string]any, len(value))
		for name, hook := range value {
			if _, nested := hook.(map[string]any); nested {
				return nil, errors.New("nested hook objects are unsupported")
			}
			wrapped, err := withReadiness(hook, wait)
			if err != nil {
				return nil, err
			}
			result[name] = wrapped
		}
		return result, nil
	default:
		return nil, errors.New("unsupported hook type")
	}
}

// Startup checks the workspace's saved contract before any DevPod command
// that can start it. An empty endpoint keeps ordinary provider selection.
func Startup(ctx context.Context, cfg config.Config, name string) (string, error) {
	dir := filepath.Join(cfg.WorkspacesDir, name, ".devcontainer")
	dc, err := readDevcontainer(filepath.Join(dir, "devcontainer.json"))
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(filepath.Join(cfg.WorkspacesDir, name)); errors.Is(statErr, os.ErrNotExist) {
			return "", nil // DevPod also accepts external workspaces by name.
		}
		return "", fmt.Errorf("workspace %s is missing .devcontainer/devcontainer.json: %w", name, err)
	}
	if err != nil {
		return "", fmt.Errorf("read %s devcontainer: %w", name, err)
	}
	args, err := runArgsList(dc)
	if err != nil {
		return "", err
	}
	mode := modeFromNetwork(cfg, args)
	custom, _ := dc["customizations"].(map[string]any)
	if marker, present := custom[networkMarker]; present && marker != string(mode) {
		return "", errors.New("saved workspace proxy mode does not match its network; check .devcontainer/devcontainer.json")
	}
	if mode != config.EgressNone {
		stack := mode.Stack()
		networks := configuredNetworks(args)
		if len(networks) != 1 || networks[0] != stack.ClientNetwork {
			return "", errors.New("workspace uses a legacy or conflicting network; migrate its devcontainer before starting it")
		}
		// Legacy generated templates have route-mutating postStart hooks and
		// cannot reliably bootstrap on an isolated Docker network.
		if custom[networkMarker] != string(mode) {
			return "", errors.New("workspace uses an older proxy template; migrate its devcontainer before starting it")
		}
		if err := validateProtectedProfile(dc, args); err != nil {
			return "", err
		}
		if _, err := os.Stat(filepath.Join(dir, readinessFile)); err != nil {
			return "", fmt.Errorf("workspace is missing %s: %w", readinessFile, err)
		}
	}
	var target string
	if mountPresent(dc, desktopSocket) {
		target, err = desktopReady(ctx)
		if err != nil {
			return "", err
		}
	}
	if mode != config.EgressNone {
		return stackReady(ctx, cfg, mode, target)
	}
	return target, nil
}
