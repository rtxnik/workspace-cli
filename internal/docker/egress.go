package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/rtxnik/workspace-cli/internal/proxyrecipe"
)

type EgressAction string

const (
	EgressUp       EgressAction = "up"
	EgressDown     EgressAction = "down"
	EgressRestart  EgressAction = "restart"
	EgressRebuild  EgressAction = "rebuild"
	EgressUpdate   EgressAction = "update"
	EgressRecreate EgressAction = "recreate"
	EgressRecover  EgressAction = "recover"
)

type stackPlan struct {
	stack         config.Egress
	proxy, backup container.InspectResponse
	guards        []egressComponent
	runningGuards []container.InspectResponse
	networks      []egressNetwork
}

func inspectStack(ctx context.Context, cli DockerClient, mode config.EgressMode, missingOK bool) (stackPlan, error) {
	stack := mode.Stack()
	plan := stackPlan{stack: stack}
	if mode == config.EgressResidential {
		primary := config.EgressPrimary.Stack()
		plan.networks = append(plan.networks, clientNetwork(primary))
		plan.guards = append(plan.guards, egressComponent{primary, true})
	}
	plan.networks = append(plan.networks, clientNetwork(stack), uplinkNetwork(stack))
	plan.guards = append(plan.guards, egressComponent{stack, true})
	var err error
	proxy := egressComponent{stack, false}
	plan.proxy, err = proxy.inspect(ctx, cli, stack.Proxy, false)
	if err != nil {
		return plan, err
	}
	plan.backup, err = proxy.inspect(ctx, cli, stack.Proxy+"-rollback", true)
	if err != nil {
		return plan, err
	}
	for _, guard := range plan.guards {
		state, err := guard.inspect(ctx, cli, guard.name(), false)
		if err != nil {
			return plan, err
		}
		plan.runningGuards = append(plan.runningGuards, state)
	}
	for _, expected := range plan.networks {
		info, err := expected.inspect(ctx, cli)
		if errdefs.IsNotFound(err) && missingOK {
			continue
		}
		if err != nil {
			return plan, fmt.Errorf("validate Docker network %s: %w", expected.name, err)
		}
		if expected.name == stack.ClientNetwork {
			if err := checkGatewayOwner(info, stack.ProxyIP, containerID(plan.proxy), containerID(plan.backup)); err != nil {
				return plan, err
			}
		}
		// Do not accept a proxy attached to a recreated network with the same name.
		for _, item := range []container.InspectResponse{plan.proxy, plan.backup} {
			if containerID(item) != "" {
				if ep := item.NetworkSettings.Networks[expected.name]; ep != nil && ep.NetworkID != info.ID {
					// Docker fills endpoint IDs on first start. A never-started candidate can be discarded during rollback.
					if item.ID == containerID(plan.proxy) && containerID(plan.backup) != "" &&
						item.State.Status == "created" && !item.State.Running && ep.NetworkID == "" {
						continue
					}
					return plan, fmt.Errorf("%s is attached to the wrong Docker network ID for %s", item.Name, expected.name)
				}
			}
		}
	}
	return plan, nil
}

func containerID(v container.InspectResponse) string {
	if v.ContainerJSONBase == nil {
		return ""
	}
	return v.ID
}

var verifyEgressRecipe = proxyrecipe.VerifyEgress

func egressRecipe(cfg config.Config) (string, error) {
	pin, err := verifyEgressRecipe(cfg.ProfilesDir)
	if err != nil {
		return "", fmt.Errorf("read isolated proxy assets: %w", err)
	}
	if !pin.OK || len(pin.CombinedDigest) != 64 {
		return "", fmt.Errorf("isolated proxy assets are missing or incompatible: %s; install the matching dotfiles checkout", pin.DriftSummary())
	}
	return pin.CombinedDigest, nil
}

func StackReady(ctx context.Context, cfg config.Config, mode config.EgressMode, target string) (string, error) {
	digest, err := egressRecipe(cfg)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	cli, endpoint, err := stackDaemon(ctx, target)
	if err != nil {
		return "", err
	}
	defer func() { _ = cli.Close() }()
	plan, err := inspectStack(ctx, cli, mode, false)
	if err != nil {
		return "", fmt.Errorf("%s proxy preflight: %w; inspect with ws proxy status --mode %s", mode, err, mode)
	}
	for i, service := range append(plan.runningGuards, plan.proxy) {
		name := plan.stack.Proxy
		if i < len(plan.guards) {
			name = plan.guards[i].name()
		}
		if !isHealthy(service) {
			return "", fmt.Errorf("%s is missing or unhealthy; check ws proxy status --mode %s", name, mode)
		}
		if service.Config.Labels[egressDigestLabel] != digest {
			return "", fmt.Errorf("%s uses outdated proxy assets; run ws proxy rebuild --mode %s", name, mode)
		}
	}
	return endpoint, nil
}

type EgressStatusEntry struct {
	Name    string `json:"name"`
	Health  string `json:"health"`
	Running bool   `json:"running"`
	Present bool   `json:"present"`
}

func StackStatus(ctx context.Context, mode config.EgressMode) ([]EgressStatusEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	cli, _, err := stackDaemon(ctx, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }()
	plan, err := inspectStack(ctx, cli, mode, true)
	if err != nil {
		return nil, err
	}
	var entries []EgressStatusEntry
	add := func(name string, item container.InspectResponse) {
		e := EgressStatusEntry{Name: name, Present: containerID(item) != ""}
		if e.Present {
			e.Running = item.State.Running
			if item.State.Health != nil {
				e.Health = string(item.State.Health.Status)
			}
		}
		entries = append(entries, e)
	}
	for _, n := range plan.networks {
		_, err := n.inspect(ctx, cli)
		if err != nil && !errdefs.IsNotFound(err) {
			return nil, err
		}
		entries = append(entries, EgressStatusEntry{Name: n.name, Present: err == nil})
	}
	for i, g := range plan.guards {
		add(g.name(), plan.runningGuards[i])
	}
	add(plan.stack.Proxy, plan.proxy)
	add(plan.stack.Proxy+"-rollback", plan.backup)
	return entries, nil
}

func StackLogs(ctx context.Context, mode config.EgressMode, guard bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	cli, _, err := stackDaemon(ctx, "")
	if err != nil {
		return "", err
	}
	defer func() { _ = cli.Close() }()
	c := egressComponent{mode.Stack(), guard}
	v, err := c.inspect(ctx, cli, c.name(), false)
	if err != nil {
		return "", err
	}
	if containerID(v) == "" {
		return "", fmt.Errorf("%s is missing", c.name())
	}
	return egressLogs(ctx, cli, v.ID)
}

func CheckStackInstall(ctx context.Context, cfg config.Config, mode config.EgressMode) error {
	if _, err := egressRecipe(cfg); err != nil {
		return err
	}
	if _, err := readEgressProfile(cfg.EgressDir(), mode); err != nil {
		return err
	}
	_, err := StackStatus(ctx, mode)
	return err
}

func lockEgress(dir string) (func(), error) {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || !ownerPrivate(st) {
		return nil, fmt.Errorf("create the private egress directory %s with mode 0700", dir)
	}
	fd, err := syscall.Open(filepath.Join(dir, ".docker.lock"),
		syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open egress operation lock: %w", err)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("another egress operation holds the lock: %w", err)
	}
	return func() { _ = syscall.Close(fd) }, nil
}

// ManageStack only mutates validated, owned stack containers and matching
// networks. Existing DevPods never participate in container replacement.
func ManageStack(ctx context.Context, cfg config.Config, mode config.EgressMode, action EgressAction, version string, log *output.Log) error {
	if version != "" && !validXrayVersion.MatchString(version) {
		return errors.New("expected an Xray version in the form vX.Y.Z")
	}
	dir := cfg.EgressDir()
	unlock, err := lockEgress(dir)
	if err != nil {
		return err
	}
	defer unlock()
	probe, cancel := context.WithTimeout(ctx, timeoutWrite)
	defer cancel()
	cli, endpoint, err := stackDaemon(probe, "")
	if err != nil {
		return err
	}
	defer func() { _ = cli.Close() }()
	plan, err := inspectStack(probe, cli, mode, true)
	if err != nil {
		return err
	}
	proxy := egressComponent{plan.stack, false}
	previous, backup := containerID(plan.proxy), containerID(plan.backup)
	if action == EgressDown {
		if previous != "" {
			return stopEgress(probe, cli, previous)
		}
		return nil
	}
	digest, err := egressRecipe(cfg)
	if err != nil {
		return err
	}
	if backup != "" && action != EgressRecover {
		return fmt.Errorf("an interrupted proxy replacement left %s-rollback; run ws proxy recover --mode %s", proxy.name(), mode)
	}
	replace := action == EgressUpdate || action == EgressRebuild || action == EgressRecreate
	var profile egressProfile
	if replace || (previous == "" && backup == "") {
		profile, err = readEgressProfile(dir, mode)
		if err != nil {
			return err
		}
	}

	recipeDir := filepath.Join(cfg.ProfilesDir, "proxy")
	var proxyImage, snapshot string
	if replace || (previous == "" && backup == "") {
		if version == "" && previous != "" {
			version = plan.proxy.Config.Labels[egressXrayVersionLabel]
		}
		if action == EgressUpdate && previous != "" && version == plan.proxy.Config.Labels[egressXrayVersionLabel] &&
			plan.proxy.Config.Labels[egressDigestLabel] == digest {
			proxyImage = plan.proxy.Image
		}
		if proxyImage == "" {
			proxyImage, err = proxy.image(ctx, cli, endpoint, recipeDir, digest, version, action == EgressRebuild, log)
			if err != nil {
				return err
			}
		}
		snapshot, err = stageEgressProfile(dir, mode, profile)
		if err != nil {
			return err
		}
	}

	if snapshot != "" {
		// Keep the private snapshot in case the daemon accepted its bind
		// mount before a lossy response. Recovery can inspect it later.
		if err := validateEgressCandidate(ctx, cli, proxyImage, snapshot); err != nil {
			return err
		}
	}

	guardImages := make([]string, len(plan.guards))
	for i, guard := range plan.guards {
		rebuild, _ := guardMaintenance(action, guard.stack.Mode == mode, plan.runningGuards[i], digest)
		if containerID(plan.runningGuards[i]) == "" || rebuild {
			guardImages[i], err = guard.image(ctx, cli, endpoint, recipeDir, digest, "", rebuild, log)
			if err != nil {
				return err
			}
		}
	}
	op, cancelOp := context.WithTimeout(ctx, timeoutWrite)
	defer cancelOp()
	ids := make(map[string]string, len(plan.networks))
	for _, n := range plan.networks {
		info, err := n.ensure(op, cli)
		if err != nil {
			return err
		}
		if n.name == plan.stack.ClientNetwork {
			if err := checkGatewayOwner(info, plan.stack.ProxyIP, previous, backup); err != nil {
				return err
			}
		}
		ids[n.name] = info.ID
	}
	for i, guard := range plan.guards {
		_, restart := guardMaintenance(action, guard.stack.Mode == mode, plan.runningGuards[i], digest)
		if err := reconcileGuard(ctx, cli, guard, plan.runningGuards[i], guardImages[i], restart); err != nil {
			return err
		}
	}
	if backup != "" {
		return recoverProxy(ctx, cli, proxy, plan, ids[plan.stack.ClientNetwork])
	}
	if replace || previous == "" {
		return replaceProxy(ctx, cli, proxy, plan.proxy, ids[plan.stack.ClientNetwork], proxyImage, snapshot)
	}
	return startEgress(ctx, cli, proxy, plan.proxy, action == EgressRestart || action == EgressRecover)
}

func egressLogs(ctx context.Context, cli DockerClient, id string) (string, error) {
	stream, err := cli.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true, Tail: "50"})
	if err != nil {
		return "", err
	}
	defer func() { _ = stream.Close() }()
	var log bytes.Buffer
	if _, err := stdcopy.StdCopy(&log, &log, io.LimitReader(stream, 256*1024)); err != nil {
		return "", err
	}
	return log.String(), nil
}

// Residential installations share the primary guard, even without a primary upstream.
func guardMaintenance(action EgressAction, selected bool, prior container.InspectResponse, digest string) (rebuild, restart bool) {
	stale := containerID(prior) != "" && prior.Config.Labels[egressDigestLabel] != digest
	rebuild = (action == EgressRebuild && (selected || stale)) || (action == EgressRecover && !selected && stale)
	restart = action == EgressRecover && (selected || !isHealthy(prior))
	return rebuild, restart
}

// StackConnected counts both networks when maintenance can interrupt their shared guard.
func StackConnected(ctx context.Context, cfg config.Config, mode config.EgressMode, action EgressAction) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeoutRead)
	defer cancel()
	cli, _, err := stackDaemon(ctx, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }()
	modes := []config.EgressMode{mode}
	if action == EgressRecover || action == EgressRebuild {
		if mode == config.EgressPrimary {
			modes = append(modes, config.EgressResidential)
		} else {
			anchor := egressComponent{config.EgressPrimary.Stack(), true}
			prior, err := anchor.inspect(ctx, cli, anchor.name(), false)
			if err != nil {
				return nil, err
			}
			digest, err := egressRecipe(cfg)
			if err != nil {
				return nil, err
			}
			rebuild, restart := guardMaintenance(action, false, prior, digest)
			if rebuild || restart {
				modes = append(modes, config.EgressPrimary)
			}
		}
	}
	var names []string
	for _, affected := range modes {
		stack := affected.Stack()
		info, err := clientNetwork(stack).inspect(ctx, cli)
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, member := range info.Containers {
			if member.Name != stack.Proxy && member.Name != stack.Proxy+"-rollback" {
				names = append(names, member.Name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
