package docker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/output"
)

const (
	egressContractLabel    = "ws.egress.contract"
	egressComponentLabel   = "ws.egress.component"
	egressDigestLabel      = "ws.egress.recipe"
	egressXrayVersionLabel = "ws.egress.xray-version"
	egressContract         = "1"
	guardLockVolume        = "ws-egress-firewall-v1"
	dockerSocket           = "/var/run/docker.sock"
	egressHealthTimeout    = 85 * time.Second
)

type egressComponent struct {
	stack config.Egress
	guard bool
}

func (c egressComponent) name() string {
	if c.guard {
		return c.stack.Guard
	}
	return c.stack.Proxy
}

func (c egressComponent) target() string {
	target := string(c.stack.Mode)
	if c.guard {
		target += "-guard"
	}
	return target
}

func (c egressComponent) role() string {
	if c.guard {
		return c.target()
	}
	return c.target() + "-proxy"
}

func (c egressComponent) labels() map[string]string {
	return map[string]string{egressContractLabel: egressContract, egressComponentLabel: c.role()}
}

func (c egressComponent) inspect(ctx context.Context, cli DockerClient, name string, backup bool) (container.InspectResponse, error) {
	v, err := cli.ContainerInspect(ctx, name)
	if errdefs.IsNotFound(err) {
		return container.InspectResponse{}, nil
	}
	if err != nil {
		return v, fmt.Errorf("inspect %s: %w", name, err)
	}
	if !c.owns(v, backup) {
		return v, fmt.Errorf("container %q is incompatible with the isolated egress contract; plan a separate migration", name)
	}
	return v, nil
}

func (c egressComponent) owns(v container.InspectResponse, backup bool) bool {
	if v.ContainerJSONBase == nil || v.ID == "" || v.Config == nil || v.HostConfig == nil || v.State == nil ||
		v.Config.Labels[egressContractLabel] != egressContract || v.Config.Labels[egressComponentLabel] != c.role() {
		return false
	}
	host := v.HostConfig
	if host.RestartPolicy.Name != container.RestartPolicyUnlessStopped || len(host.Binds) != 0 ||
		len(host.PortBindings) != 0 || host.PublishAllPorts {
		return false
	}
	if c.guard {
		return host.Privileged && host.ReadonlyRootfs && host.PidMode == "host" && host.NetworkMode == "none" &&
			host.Tmpfs["/run"] != "" && host.Tmpfs["/tmp"] != "" &&
			len(host.Mounts) == 2 && hasMount(host.Mounts, mount.TypeBind, dockerSocket, dockerSocket, false) &&
			hasMount(host.Mounts, mount.TypeVolume, guardLockVolume, "/guard-lock", false) &&
			slices.Contains(v.Config.Env, "WS_TARGET_DISCOVERY=devpod")
	}
	if host.Privileged || host.PidMode != "" || host.NetworkMode != container.NetworkMode(c.stack.ClientNetwork) ||
		!slices.ContainsFunc(host.CapAdd, func(cap string) bool { return strings.TrimPrefix(cap, "CAP_") == "NET_ADMIN" }) || len(host.Mounts) != 1 ||
		!hasMount(host.Mounts, mount.TypeBind, host.Mounts[0].Source, "/etc/xray", true) ||
		!filepath.IsAbs(host.Mounts[0].Source) ||
		!slices.Contains(v.Config.Env, "WS_PROXY_FIXED_EGRESS=1") ||
		!slices.Contains(v.Config.Env, "WS_PROXY_GUARD_REQUIRED=1") ||
		!slices.Contains(v.Config.Env, "WS_PROXY_REQUIRE_SEPARATE_UPLINK=1") ||
		!slices.Contains(v.Config.Env, "WS_PROXY_CLIENT_SUBNET="+c.stack.ClientSubnet) {
		return false
	}
	for name, value := range proxySysctls() {
		if host.Sysctls[name] != value {
			return false
		}
	}
	if v.NetworkSettings == nil {
		return false
	}
	uplink := v.NetworkSettings.Networks[c.stack.UplinkNetwork]
	clientNet := v.NetworkSettings.Networks[c.stack.ClientNetwork]
	if uplink == nil || uplink.GwPriority != 1 {
		return false
	}
	if backup && len(v.NetworkSettings.Networks) == 1 && clientNet == nil {
		return true
	}
	return len(v.NetworkSettings.Networks) == 2 && clientNet != nil &&
		clientNet.IPAMConfig != nil && clientNet.IPAMConfig.IPv4Address == c.stack.ProxyIP &&
		(clientNet.IPAddress == "" || clientNet.IPAddress == c.stack.ProxyIP)
}

func hasMount(mounts []mount.Mount, kind mount.Type, source, target string, readOnly bool) bool {
	for _, m := range mounts {
		if m.Type == kind && m.Source == source && m.Target == target && m.ReadOnly == readOnly {
			return true
		}
	}
	return false
}

func proxySysctls() map[string]string {
	sysctls := map[string]string{"net.ipv4.ip_forward": "0"}
	for _, iface := range []string{"all", "default", "lo"} {
		sysctls["net.ipv4.conf."+iface+".rp_filter"] = "0"
		sysctls["net.ipv4.conf."+iface+".route_localnet"] = "1"
		sysctls["net.ipv6.conf."+iface+".disable_ipv6"] = "1"
	}
	return sysctls
}

func (c egressComponent) create(ctx context.Context, cli DockerClient, image, snapshot string) (string, error) {
	spec := &container.Config{Image: image, Labels: c.labels()}
	host := &container.HostConfig{RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}}
	var networks *network.NetworkingConfig
	if c.guard {
		spec.Env = []string{"WS_TARGET_DISCOVERY=devpod"}
		host.NetworkMode, host.PidMode = "none", "host"
		host.Privileged, host.ReadonlyRootfs = true, true
		host.Tmpfs = map[string]string{"/run": "mode=0755", "/tmp": "mode=1777"}
		host.Mounts = []mount.Mount{
			{Type: mount.TypeBind, Source: dockerSocket, Target: dockerSocket},
			{Type: mount.TypeVolume, Source: guardLockVolume, Target: "/guard-lock"},
		}
	} else {
		spec.Env = []string{"WS_PROXY_FIXED_EGRESS=1", "WS_PROXY_GUARD_REQUIRED=1",
			"WS_PROXY_REQUIRE_SEPARATE_UPLINK=1", "WS_PROXY_CLIENT_SUBNET=" + c.stack.ClientSubnet}
		host.NetworkMode = container.NetworkMode(c.stack.ClientNetwork)
		host.CapAdd = []string{"CAP_NET_ADMIN"}
		host.Sysctls = proxySysctls()
		host.Mounts = []mount.Mount{{Type: mount.TypeBind, Source: snapshot, Target: "/etc/xray", ReadOnly: true}}
		networks = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			c.stack.ClientNetwork: c.clientEndpoint(),
			c.stack.UplinkNetwork: {GwPriority: 1},
		}}
	}
	v, err := cli.ContainerCreate(ctx, spec, host, networks, nil, c.name())
	return v.ID, err
}

func (c egressComponent) clientEndpoint() *network.EndpointSettings {
	return &network.EndpointSettings{IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: c.stack.ProxyIP}}
}

func isHealthy(v container.InspectResponse) bool {
	return v.ContainerJSONBase != nil && v.State != nil && v.State.Running && !v.State.Paused &&
		!v.State.Restarting && v.State.Health != nil && v.State.Health.Status == container.Healthy
}

var readyPoll = time.Second

func waitEgress(ctx context.Context, cli DockerClient, id, name string) error {
	ctx, cancel := context.WithTimeout(ctx, egressHealthTimeout)
	defer cancel()
	ticker := time.NewTicker(readyPoll)
	defer ticker.Stop()
	for {
		v, err := cli.ContainerInspect(ctx, id)
		if err != nil {
			return fmt.Errorf("inspect %s startup: %w", name, err)
		}
		if isHealthy(v) {
			return nil
		}
		if v.State == nil || v.State.Health == nil || (!v.State.Running && !v.State.Restarting && v.State.ExitCode != 0) {
			return fmt.Errorf("%s failed to start with health checks; see ws proxy logs", name)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not become healthy; check the guard, upstream and exit policy: %w", name, ctx.Err())
		case <-ticker.C:
		}
	}
}

var validXrayVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

func dockerCLIEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(value string) bool {
		return strings.HasPrefix(value, "DOCKER_HOST=") || strings.HasPrefix(value, "DOCKER_CONTEXT=") ||
			strings.HasPrefix(value, "DOCKER_API_VERSION=") || strings.HasPrefix(value, "DOCKER_BUILDKIT=")
	})
}

var runEgressBuild = func(ctx context.Context, log *output.Log, args []string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = dockerCLIEnv()
	cmd.Env = append(cmd.Env, "DOCKER_BUILDKIT=1")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if log != nil {
		cmd.Stdout, cmd.Stderr = log.File(), log.File()
	}
	return cmd.Run()
}

func (c egressComponent) image(ctx context.Context, cli DockerClient, endpoint, dir, digest, version string, rebuild bool, log *output.Log) (string, error) {
	if c.guard {
		version = ""
	}
	tag := "ws-egress/" + c.target() + ":" + egressContract + "-" + digest[:16]
	if version != "" {
		tag += "-" + version
	}
	inspect := func(ctx context.Context) (string, error) {
		probeCtx, cancel := context.WithTimeout(ctx, timeoutRead)
		defer cancel()
		v, _, err := cli.ImageInspectWithRaw(probeCtx, tag)
		if err != nil {
			return "", err
		}
		if v.ID == "" || v.Config == nil || v.Config.Labels[egressDigestLabel] != digest ||
			v.Config.Labels[egressContractLabel] != egressContract || v.Config.Labels[egressComponentLabel] != c.role() ||
			(!c.guard && !validXrayVersion.MatchString(v.Config.Labels[egressXrayVersionLabel])) {
			return "", fmt.Errorf("image %s does not match the pinned egress assets", tag)
		}
		return v.ID, nil
	}
	if !rebuild {
		id, err := inspect(ctx)
		if !errdefs.IsNotFound(err) {
			return id, err
		}
	}
	args := []string{"--host", endpoint, "build", "--target", c.target(), "--tag", tag,
		"--label", egressContractLabel + "=" + egressContract, "--label", egressDigestLabel + "=" + digest}
	if rebuild {
		args = append(args, "--no-cache")
	}
	if version != "" {
		args = append(args, "--build-arg", "XRAY_VERSION="+version)
	}
	if err := runEgressBuild(ctx, log, append(args, dir)); err != nil {
		return "", fmt.Errorf("build %s from dotfiles: %w", c.target(), err)
	}
	return inspect(ctx)
}

func stopEgress(ctx context.Context, cli DockerClient, id string) error {
	seconds := 10
	return cli.ContainerStop(ctx, id, container.StopOptions{Timeout: &seconds})
}

func removeEgressContainer(cli DockerClient, id string) error {
	if id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeoutWrite)
	defer cancel()
	err := cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true})
	if errdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func (c egressComponent) launch(ctx context.Context, cli DockerClient, image, snapshot string) (string, error) {
	op, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	id, err := c.create(op, cli, image, snapshot)
	if err != nil {
		return id, fmt.Errorf("create %s: %w", c.name(), err)
	}
	if id == "" {
		return "", errors.New("missing container ID in Docker response")
	}
	if err := cli.ContainerStart(op, id, container.StartOptions{}); err != nil {
		return id, fmt.Errorf("start %s: %w", c.name(), err)
	}
	return id, waitEgress(ctx, cli, id, c.name())
}

// validateEgressCandidate uses the pinned image's config preparer and Xray
// parser in a disposable container with no network. The previous gateway
// and both client networks remain untouched until this succeeds.
func validateEgressCandidate(ctx context.Context, cli DockerClient, image, snapshot string) error {
	ctx, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	v, err := cli.ContainerCreate(ctx, &container.Config{
		Image:           image,
		Cmd:             []string{"--validate"},
		NetworkDisabled: true,
		Healthcheck:     &container.HealthConfig{Test: []string{"NONE"}},
	}, &container.HostConfig{
		NetworkMode: "none",
		CapAdd:      []string{"CAP_NET_ADMIN"}, // Xray's file capability must be in the bounding set.
		Mounts:      []mount.Mount{{Type: mount.TypeBind, Source: snapshot, Target: "/etc/xray", ReadOnly: true}},
	}, nil, nil, "")
	if err != nil {
		return errors.Join(fmt.Errorf("create isolated profile validation container: %w", err), removeEgressContainer(cli, v.ID))
	}
	if v.ID == "" {
		return errors.New("missing profile validation container ID in Docker response")
	}
	err = cli.ContainerStart(ctx, v.ID, container.StartOptions{})
	if err == nil {
		err = waitProfileValidation(ctx, cli, v.ID)
	}
	return errors.Join(err, removeEgressContainer(cli, v.ID))
}

func waitProfileValidation(ctx context.Context, cli DockerClient, id string) error {
	ticker := time.NewTicker(readyPoll)
	defer ticker.Stop()
	for {
		v, err := cli.ContainerInspect(ctx, id)
		if err != nil {
			return fmt.Errorf("inspect isolated profile validation: %w", err)
		}
		if v.State != nil && (v.State.Status == "exited" || v.State.Dead) {
			if v.State.ExitCode == 0 && !v.State.Dead {
				return nil
			}
			return errors.New("candidate Xray rejected the private profile, check the pinned IPs, credentials and selected transport in the source JSON")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("validate private proxy profile: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
