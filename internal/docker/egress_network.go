package docker

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/network"
	"github.com/rtxnik/workspace-cli/internal/config"
)

const (
	bridgeNameOption  = "com.docker.network.bridge.name"
	gatewayModeOption = "com.docker.network.bridge.gateway_mode_ipv4"
)

type egressNetwork struct {
	name, subnet, gateway, bridge, pool string
}

func (n egressNetwork) internal() bool { return n.bridge != "" }

func clientNetwork(s config.Egress) egressNetwork {
	return egressNetwork{s.ClientNetwork, s.ClientSubnet, s.ClientGateway, s.ClientBridge, s.ClientPool}
}

func uplinkNetwork(s config.Egress) egressNetwork {
	return egressNetwork{name: s.UplinkNetwork, subnet: s.UplinkSubnet, gateway: s.UplinkGateway}
}

func (n egressNetwork) inspect(ctx context.Context, cli DockerClient) (network.Inspect, error) {
	info, err := cli.NetworkInspect(ctx, n.name, network.InspectOptions{})
	if err != nil {
		return info, err
	}
	mode := info.Options[gatewayModeOption]
	if info.Name != n.name || info.ID == "" || info.Driver != "bridge" ||
		info.Scope != "local" || info.ConfigOnly || info.Ingress ||
		info.Internal != n.internal() || !info.EnableIPv4 || info.EnableIPv6 ||
		info.IPAM.Driver != "default" || len(info.IPAM.Config) != 1 ||
		info.IPAM.Config[0].Subnet != n.subnet || info.IPAM.Config[0].Gateway != n.gateway ||
		(info.IPAM.Config[0].IPRange != "" && info.IPAM.Config[0].IPRange != n.pool) ||
		(n.internal() && (mode != "isolated" || info.Options[bridgeNameOption] != n.bridge)) ||
		(!n.internal() && mode != "" && mode != "nat") {
		return info, fmt.Errorf("existing Docker network %q conflicts with the required bridge %s (internal=%t, IPv6 disabled), plan a separate migration",
			n.name, n.subnet, n.internal())
	}
	return info, nil
}

func (n egressNetwork) ensure(ctx context.Context, cli DockerClient) (network.Inspect, error) {
	info, err := n.inspect(ctx, cli)
	if !errdefs.IsNotFound(err) {
		return info, err
	}
	enable, disable := true, false
	opts := network.CreateOptions{
		Driver: "bridge", Internal: n.internal(), EnableIPv4: &enable, EnableIPv6: &disable,
		IPAM: &network.IPAM{Driver: "default", Config: []network.IPAMConfig{{Subnet: n.subnet, Gateway: n.gateway, IPRange: n.pool}}},
	}
	if n.internal() {
		opts.Options = map[string]string{bridgeNameOption: n.bridge, gatewayModeOption: "isolated"}
	}
	if _, err := cli.NetworkCreate(ctx, n.name, opts); err != nil && !errdefs.IsConflict(err) {
		return info, fmt.Errorf("create Docker network %s: %w", n.name, err)
	}
	// Never mutate or delete a conflicting network, including one created
	// by another process between the earlier read and create.
	return n.inspect(ctx, cli)
}

func checkGatewayOwner(info network.Inspect, ip string, allowed ...string) error {
	for id, ep := range info.Containers {
		addr, err := netip.ParsePrefix(ep.IPv4Address)
		if err != nil || addr.Addr().String() != ip {
			continue
		}
		ok := false
		for _, allowedID := range allowed {
			ok = ok || (allowedID != "" && id == allowedID)
		}
		if !ok {
			return fmt.Errorf("reserved proxy IP %s on %s belongs to another container (%s); plan a separate migration",
				ip, info.Name, strings.TrimPrefix(ep.Name, "/"))
		}
	}
	return nil
}
