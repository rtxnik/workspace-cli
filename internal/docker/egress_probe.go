package docker

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/docker/docker/api/types/network"
	"github.com/rtxnik/workspace-cli/internal/config"
)

var egressExec = func(ctx context.Context, endpoint, id string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--host", endpoint, "exec", id}, args...)...)
	cmd.Env = dockerCLIEnv()
	return cmd.Output()
}

type EgressProbe struct {
	Workspace        string `json:"workspace"`
	Tunneled         bool   `json:"tunneled"`
	DNS              string `json:"dns"`
	IPv6DefaultRoute string `json:"ipv6DefaultRoute"`
}

// ProbeStack verifies the datapath of an already running, exclusively
// attached DevPod. It sends no probe from the host or an unverified target.
func ProbeStack(ctx context.Context, cfg config.Config, mode config.EgressMode, requested string) (EgressProbe, error) {
	var result EgressProbe
	endpoint, err := StackReady(ctx, cfg, mode, "")
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, egressHealthTimeout)
	defer cancel()
	cli, _, err := stackDaemon(ctx, endpoint)
	if err != nil {
		return result, err
	}
	defer func() { _ = cli.Close() }()
	stack := mode.Stack()
	info, err := clientNetwork(stack).inspect(ctx, cli)
	if err != nil {
		return result, err
	}
	id, name, err := probeTarget(ctx, cli, info, requested)
	if err != nil {
		return result, err
	}
	result.Workspace = name
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, timeoutRead)
		defer cancel()
		return egressExec(ctx, endpoint, id, args...)
	}
	route, err := run("ip", "-4", "route", "show", "default")
	lines := strings.Split(strings.TrimSpace(string(route)), "\n")
	if err != nil || len(lines) != 1 {
		return result, fmt.Errorf("%s needs one readable IPv4 default route", name)
	}
	gateway, err := parseDefaultRouteVia(lines[0])
	if err != nil || gateway != stack.ProxyIP {
		return result, fmt.Errorf("%s does not use the selected proxy gateway", name)
	}
	v6, err := run("ip", "-6", "route", "show", "default")
	if err != nil || len(strings.TrimSpace(string(v6))) != 0 {
		return result, fmt.Errorf("%s did not prove absence of an IPv6 default route", name)
	}
	result.IPv6DefaultRoute = "absent"
	resolver, err := run("cat", "/etc/resolv.conf")
	if err != nil || !onlyProxyResolver(string(resolver)) {
		return result, fmt.Errorf("%s is missing the selected proxy resolver", name)
	}
	out, err := run("getent", "-s", "dns", "ahostsv4", "get.chezmoi.io")
	if err != nil || len(out) == 0 {
		return result, fmt.Errorf("%s could not resolve a public name through the proxy", name)
	}
	result.DNS = "resolved"
	proxy, err := (egressComponent{stack, false}).inspect(ctx, cli, stack.Proxy, false)
	if err != nil || !isHealthy(proxy) {
		return result, fmt.Errorf("%s is no longer ready", stack.Proxy)
	}
	probeCtx, cancelIP := context.WithTimeout(ctx, timeoutRead)
	defer cancelIP()
	want, err := egressExec(probeCtx, endpoint, proxy.ID, "cat", "/run/ws-fixed-egress.expected")
	if err != nil || !publicIPv4(strings.TrimSpace(string(want))) {
		return result, errors.New("could not read the verified proxy exit policy")
	}
	trace, err := run("curl", "--disable", "--noproxy", "*", "-4fsS", "--max-time", "5",
		"--max-filesize", "16384", "https://1.1.1.1/cdn-cgi/trace")
	if err != nil || observedExit(string(trace)) != strings.TrimSpace(string(want)) {
		return result, fmt.Errorf("%s could not confirm the expected public exit", name)
	}
	result.Tunneled = true
	return result, nil
}

func probeTarget(ctx context.Context, cli DockerClient, info network.Inspect, requested string) (string, string, error) {
	ids := make([]string, 0, len(info.Containers))
	for id := range info.Containers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		item, err := cli.ContainerInspect(ctx, id)
		if err != nil || item.ContainerJSONBase == nil || item.ID != id || item.Config == nil ||
			item.State == nil || !item.State.Running || item.State.Paused || item.NetworkSettings == nil {
			continue
		}
		podID := item.Config.Labels["dev.containers.id"]
		name := strings.TrimPrefix(item.Name, "/")
		if podID == "" || item.Config.Labels["devpod.user"] == "" ||
			(requested != "" && requested != name && requested != id && requested != podID) {
			continue
		}
		links := item.NetworkSettings.Networks
		if len(links) == 1 && links[info.Name] != nil && links[info.Name].NetworkID == info.ID {
			return id, name, nil
		}
	}
	return "", "", errors.New("no matching running DevPod on the isolated client network; start one before probing")
}

func onlyProxyResolver(contents string) bool {
	count := 0
	for _, line := range strings.Split(contents, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 0 && fields[0] == "nameserver" {
			count++
			if len(fields) != 2 || fields[1] != "1.1.1.1" {
				return false
			}
		}
	}
	return count == 1
}

func observedExit(trace string) string {
	var exit string
	for _, line := range strings.Split(trace, "\n") {
		if value, ok := strings.CutPrefix(line, "ip="); ok {
			if exit != "" || !publicIPv4(value) {
				return ""
			}
			exit = value
		}
	}
	return exit
}
