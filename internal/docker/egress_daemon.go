package docker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/docker/docker/api/types/system"
	"github.com/docker/docker/api/types/versions"
	"github.com/docker/docker/client"
	"github.com/rtxnik/workspace-cli/internal/procx"
)

const minDockerAPI = "1.48"

type egressClient interface {
	DockerClient
	Info(context.Context) (system.Info, error)
}

// Resolve the endpoint the Docker CLI and the local DevPod provider use.
// FromEnv alone misses the selected Docker Desktop context.
func dockerEndpoint(ctx context.Context) (string, error) {
	host := os.Getenv("DOCKER_HOST")
	if os.Getenv("DOCKER_CONTEXT") != "" || host == "" {
		args := []string{"context", "inspect", "--format", "{{.Endpoints.docker.Host}}"}
		if current := os.Getenv("DOCKER_CONTEXT"); current != "" {
			args = append(args, current)
		}
		out, err := procx.Run(ctx, timeoutRead, "docker", args...)
		if err != nil {
			return "", fmt.Errorf("resolve Docker context: %w", err)
		}
		host = strings.TrimSpace(string(out))
	}
	path, unix := strings.CutPrefix(host, "unix://")
	if !unix || !filepath.IsAbs(path) || strings.ContainsAny(path, "\r\n") {
		return "", fmt.Errorf("managed networking and the Desktop SSH mount require a local Docker Unix endpoint")
	}
	return host, nil
}

var newEgressClient = func(host string) (egressClient, error) {
	return client.NewClientWithOpts(client.WithHost(host), client.WithAPIVersionNegotiation())
}

func stackDaemon(ctx context.Context, host string) (egressClient, string, error) {
	if host == "" {
		var err error
		host, err = dockerEndpoint(ctx)
		if err != nil {
			return nil, "", err
		}
	}
	cli, err := newEgressClient(host)
	if err != nil {
		return nil, "", err
	}
	ping, err := cli.Ping(ctx)
	if err != nil {
		_ = cli.Close()
		return nil, "", fmt.Errorf("Docker daemon is unreachable: %w", err)
	}
	if versions.LessThan(ping.APIVersion, minDockerAPI) {
		_ = cli.Close()
		return nil, "", fmt.Errorf("Docker Engine API %s or newer is required for isolated gateways and uplink priority", minDockerAPI)
	}
	info, err := cli.Info(ctx)
	if err != nil {
		_ = cli.Close()
		return nil, "", fmt.Errorf("inspect Docker daemon: %w", err)
	}
	if info.OSType != "linux" || info.Swarm.LocalNodeState == "active" || hasDockerSecurityOption(info.SecurityOptions, "name=rootless") ||
		hasDockerSecurityOption(info.SecurityOptions, "name=userns") {
		_ = cli.Close()
		return nil, "", fmt.Errorf("managed networking needs a rootful Linux Docker Engine outside Swarm, without daemon user-namespace remapping")
	}
	return cli, host, nil
}

func hasDockerSecurityOption(options []string, name string) bool {
	for _, option := range options {
		if option == name || strings.HasPrefix(option, name+",") {
			return true
		}
	}
	return false
}

func CheckDesktopSSHAgent(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeoutRead)
	defer cancel()
	host, err := dockerEndpoint(ctx)
	if err != nil {
		return "", err
	}
	cli, err := newEgressClient(host)
	if err != nil {
		return "", err
	}
	defer func() { _ = cli.Close() }()
	info, err := cli.Info(ctx)
	if err != nil {
		return "", fmt.Errorf("check Docker Desktop SSH socket target: %w", err)
	}
	if info.OSType != "linux" || info.OperatingSystem != "Docker Desktop" {
		return "", fmt.Errorf("WS_DOCKER_DESKTOP_SSH_AGENT=1 requires a local Docker Desktop engine on macOS")
	}
	return host, nil
}
