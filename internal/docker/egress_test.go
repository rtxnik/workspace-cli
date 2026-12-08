package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/system"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/output"
	"github.com/rtxnik/workspace-cli/internal/proxyrecipe"
)

const testRecipeDigest = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"

type stackFixture struct {
	DockerClient // any unmodelled operation fails the test
	networks     map[string]network.Inspect
	containers   map[string]container.InspectResponse
	images       map[string]image.InspectResponse
	actions      []string
	builds       [][]string
	next         int
	failOnce     string
	badProfile   bool
	os           string
}

func (f *stackFixture) Close() error { return nil }
func (f *stackFixture) Ping(context.Context) (types.Ping, error) {
	return types.Ping{APIVersion: "1.48"}, nil
}
func (f *stackFixture) Info(context.Context) (system.Info, error) {
	return system.Info{OSType: "linux", OperatingSystem: f.os}, nil
}
func (f *stackFixture) NetworkInspect(_ context.Context, name string, _ network.InspectOptions) (network.Inspect, error) {
	if result, ok := f.networks[name]; ok {
		return result, nil
	}
	return network.Inspect{}, errdefs.ErrNotFound
}
func (f *stackFixture) NetworkCreate(_ context.Context, name string, opts network.CreateOptions) (network.CreateResponse, error) {
	f.actions = append(f.actions, "network "+name)
	v := network.Inspect{ID: name + "-id", Name: name, Driver: opts.Driver, Internal: opts.Internal,
		EnableIPv4: *opts.EnableIPv4, EnableIPv6: *opts.EnableIPv6, IPAM: *opts.IPAM, Scope: "local",
		Options: opts.Options, Containers: make(map[string]network.EndpointResource)}
	f.networks[name] = v
	return network.CreateResponse{ID: v.ID}, nil
}
func (f *stackFixture) ImageInspectWithRaw(_ context.Context, id string) (image.InspectResponse, []byte, error) {
	if img, ok := f.images[id]; ok {
		return img, nil, nil
	}
	return image.InspectResponse{}, nil, errdefs.ErrNotFound
}
func (f *stackFixture) find(key string) (string, container.InspectResponse, bool) {
	for name, v := range f.containers {
		if name == key || v.ID == key {
			return name, v, true
		}
	}
	return "", container.InspectResponse{}, false
}
func (f *stackFixture) ContainerInspect(_ context.Context, key string) (container.InspectResponse, error) {
	_, v, ok := f.find(key)
	if !ok {
		return v, errdefs.ErrNotFound
	}
	return v, nil
}
func (f *stackFixture) ContainerCreate(_ context.Context, c *container.Config, h *container.HostConfig, n *network.NetworkingConfig, _ *ocispec.Platform, name string) (container.CreateResponse, error) {
	if name == "" {
		if !slices.Equal([]string(c.Cmd), []string{"--validate"}) || h.NetworkMode != "none" ||
			!c.NetworkDisabled || h.Privileged || len(h.Mounts) != 1 || !h.Mounts[0].ReadOnly ||
			len(h.Binds) != 0 || n != nil {
			return container.CreateResponse{}, errors.New("unsafe validation container")
		}
		name = "profile-validation"
	}

	f.actions = append(f.actions, "create "+name)
	if _, ok := f.containers[name]; ok {
		return container.CreateResponse{}, errdefs.ErrConflict
	}
	if c.Labels == nil {
		c.Labels = make(map[string]string)
	}
	for _, img := range f.images {
		if c.Image == img.ID {
			for k, v := range img.Config.Labels {
				c.Labels[k] = v
			}
		}
	}
	f.next++
	id := fmt.Sprintf("fixture-%d", f.next)
	links := make(map[string]*network.EndpointSettings)
	if n != nil {
		for key, entry := range n.EndpointsConfig {
			links[key] = entry
		}
	}
	f.containers[name] = container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: id, Name: "/" + name, HostConfig: h, Image: c.Image,
			State: &container.State{Status: "created", Health: &container.Health{Status: container.Starting}}},
		Config: c, NetworkSettings: &container.NetworkSettings{Networks: links},
	}
	return container.CreateResponse{ID: id}, nil
}
func (f *stackFixture) ContainerStart(_ context.Context, id string, _ container.StartOptions) error {
	name, v, ok := f.find(id)
	if !ok {
		return errdefs.ErrNotFound
	}
	f.actions = append(f.actions, "start "+name)
	if name == "profile-validation" {
		v.State.Status = "exited"
		if f.badProfile {
			v.State.ExitCode = 1
		}
		return nil
	}

	if f.failOnce == name {
		f.failOnce = ""
		return errors.New("synthetic start failure")
	}
	for key, entry := range v.NetworkSettings.Networks {
		n := f.networks[key]
		entry.NetworkID = n.ID
		if entry.IPAMConfig != nil {
			entry.IPAddress = entry.IPAMConfig.IPv4Address
			n.Containers[id] = network.EndpointResource{Name: name, IPv4Address: entry.IPAddress + "/16"}
		}
	}
	v.State.Status, v.State.Running, v.State.Health.Status = "running", true, container.Healthy
	return nil
}
func (f *stackFixture) ContainerStop(_ context.Context, id string, _ container.StopOptions) error {
	name, v, ok := f.find(id)
	if !ok {
		return errdefs.ErrNotFound
	}
	f.actions = append(f.actions, "stop "+name)
	for key, endpoint := range v.NetworkSettings.Networks {
		endpoint.IPAddress = ""
		delete(f.networks[key].Containers, id)
	}
	v.State.Status, v.State.Running, v.State.Health.Status = "exited", false, container.Unhealthy
	return nil
}
func (f *stackFixture) ContainerRename(_ context.Context, id, newName string) error {
	name, v, ok := f.find(id)
	if !ok {
		return errdefs.ErrNotFound
	}
	if _, exists := f.containers[newName]; exists {
		return errdefs.ErrConflict
	}
	f.actions = append(f.actions, "rename "+name+" "+newName)
	delete(f.containers, name)
	v.Name = "/" + newName
	f.containers[newName] = v
	return nil
}
func (f *stackFixture) NetworkDisconnect(_ context.Context, netID, id string, _ bool) error {
	_, v, ok := f.find(id)
	if !ok {
		return errdefs.ErrNotFound
	}
	for name, n := range f.networks {
		if n.ID == netID {
			f.actions = append(f.actions, "detach "+name)
			delete(v.NetworkSettings.Networks, name)
			delete(n.Containers, id)
			return nil
		}
	}
	return errdefs.ErrNotFound
}
func (f *stackFixture) NetworkConnect(_ context.Context, netID, id string, opts *network.EndpointSettings) error {
	_, v, ok := f.find(id)
	if !ok {
		return errdefs.ErrNotFound
	}
	for name, n := range f.networks {
		if n.ID == netID {
			f.actions = append(f.actions, "attach "+name)
			v.NetworkSettings.Networks[name] = opts
			return nil
		}
	}
	return errdefs.ErrNotFound
}
func (f *stackFixture) ContainerRemove(_ context.Context, id string, _ container.RemoveOptions) error {
	name, _, ok := f.find(id)
	if !ok {
		return errdefs.ErrNotFound
	}
	f.actions = append(f.actions, "remove "+name)
	delete(f.containers, name)
	for _, n := range f.networks {
		delete(n.Containers, id)
	}
	return nil
}

func testStackFixture(t *testing.T) (config.Config, *stackFixture) {
	t.Helper()
	f := &stackFixture{networks: make(map[string]network.Inspect),
		containers: make(map[string]container.InspectResponse), images: make(map[string]image.InspectResponse)}
	oldClient, oldBuild, oldVerify := newEgressClient, runEgressBuild, verifyEgressRecipe
	t.Cleanup(func() { newEgressClient, runEgressBuild, verifyEgressRecipe = oldClient, oldBuild, oldVerify })
	t.Setenv("DOCKER_HOST", "unix:///fixture/docker.sock")
	t.Setenv("DOCKER_CONTEXT", "")
	newEgressClient = func(host string) (egressClient, error) {
		if host != "unix:///fixture/docker.sock" {
			t.Fatalf("wrong Docker endpoint %s", host)
		}
		return f, nil
	}
	verifyEgressRecipe = func(string) (proxyrecipe.Result, error) {
		return proxyrecipe.Result{OK: true, CombinedDigest: testRecipeDigest}, nil
	}
	runEgressBuild = func(_ context.Context, _ *output.Log, argv []string) error {
		f.builds = append(f.builds, slices.Clone(argv))
		if len(argv) < 8 || !slices.Equal(argv[:3], []string{"--host", "unix:///fixture/docker.sock", "build"}) {
			t.Fatalf("unexpected build: %v", argv)
		}
		value := func(flag string) string {
			i := slices.Index(argv, flag)
			if i == -1 {
				return ""
			}
			return argv[i+1]
		}
		target := value("--target")
		tag := value("--tag")
		role := target
		if !strings.HasSuffix(target, "-guard") {
			role += "-proxy"
		}
		version := strings.TrimPrefix(value("--build-arg"), "XRAY_VERSION=")
		if version == "" {
			version = "v26.2.6"
		}
		raw, err := json.Marshal(map[string]any{"Id": "sha256:" + tag, "Config": map[string]any{"Labels": map[string]string{
			egressDigestLabel: testRecipeDigest, egressContractLabel: egressContract, egressComponentLabel: role, egressXrayVersionLabel: version,
		}}})
		if err != nil {
			t.Fatal(err)
		}
		var result image.InspectResponse
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		f.images[tag] = result
		return nil
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WS_EGRESS_DIR", dir)
	profiles := map[string]string{
		"primary":     `{"endpointIPv4":"8.8.8.8","exitIPv4":"1.1.1.1","outbound":{"protocol":"vless","settings":{"vnext":[{"address":"8.8.8.8","port":443,"users":[{"id":"synthetic"}]}]},"streamSettings":{"network":"tcp","security":"tls"}}}`,
		"residential": `{"endpointIPv4":"8.8.8.8","exitIPv4":"1.1.1.1","udpRelayIPv4":"9.9.9.9","outbound":{"protocol":"socks","settings":{"address":"8.8.8.8","port":1080,"user":"synthetic","pass":"fixture"}}}`,
	}
	for mode, data := range profiles {
		if err := os.WriteFile(filepath.Join(dir, mode+".json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return config.Config{ProfilesDir: t.TempDir()}, f
}

func TestManagedStackLifecycle(t *testing.T) {
	for _, mode := range []config.EgressMode{config.EgressPrimary, config.EgressResidential} {
		t.Run(string(mode), func(t *testing.T) {
			cfg, f := testStackFixture(t)
			stack := mode.Stack()
			run := func(action EgressAction, version string) error {
				return ManageStack(t.Context(), cfg, mode, action, version, nil)
			}
			if _, err := StackReady(t.Context(), cfg, mode, ""); err == nil || len(f.actions) != 0 {
				t.Fatalf("missing stack ready or mutated state: %v %v", err, f.actions)
			}
			if err := run(EgressUp, ""); err != nil {
				t.Fatal(err)
			}
			client := f.networks[stack.ClientNetwork]
			uplink := f.networks[stack.UplinkNetwork]
			p, g := f.containers[stack.Proxy], f.containers[stack.Guard]
			if !client.Internal || client.EnableIPv6 || client.Options[gatewayModeOption] != "isolated" ||
				client.Options[bridgeNameOption] != stack.ClientBridge || client.IPAM.Config[0].IPRange != stack.ClientPool || uplink.Internal || uplink.EnableIPv6 ||
				len(p.NetworkSettings.Networks) != 2 || p.HostConfig.Sysctls["net.ipv4.ip_forward"] != "0" ||
				p.HostConfig.Privileged || len(p.HostConfig.Mounts) != 1 || !p.HostConfig.Mounts[0].ReadOnly ||
				!g.HostConfig.Privileged || g.HostConfig.NetworkMode != "none" || g.HostConfig.PidMode != "host" ||
				g.Config.Env[0] != "WS_TARGET_DISCOVERY=devpod" || g.HostConfig.Mounts[0].Source != dockerSocket {
				t.Fatalf("wrong resources: proxy %v guard %v client %v uplink %v", p.Config.Env, g.Config.Env, client, uplink)
			}
			if mode == config.EgressResidential {
				primary := config.EgressPrimary.Stack()
				if !isHealthy(f.containers[primary.Guard]) || containerID(f.containers[primary.Proxy]) != "" ||
					slices.Index(f.actions, "start "+primary.Guard) >= slices.Index(f.actions, "start "+stack.Guard) {
					t.Fatalf("wrong primary anchor lifecycle: %v", f.actions)
				}
			}
			if _, err := StackReady(t.Context(), cfg, mode, ""); err != nil {
				t.Fatal(err)
			}
			mutationCount := len(f.actions)
			if err := run(EgressUp, ""); err != nil || len(f.actions) != mutationCount {
				t.Fatalf("idempotent up = %v, %v", err, f.actions)
			}
			if err := run(EgressRestart, ""); err != nil || f.containers[stack.Proxy].ID != p.ID {
				t.Fatalf("restart changed proxy identity: %v", err)
			}
			if err := run(EgressUpdate, "v26.3.1"); err != nil {
				t.Fatal(err)
			}
			next := f.containers[stack.Proxy]
			if next.ID == p.ID || f.networks[stack.ClientNetwork].ID != client.ID || next.Config.Labels[egressXrayVersionLabel] != "v26.3.1" {
				t.Fatal("update changed the network or failed to advance the image")
			}
			if err := run(EgressRebuild, ""); err != nil {
				t.Fatal(err)
			}
			lastGood := f.containers[stack.Proxy]
			if lastGood.Config.Labels[egressXrayVersionLabel] != "v26.3.1" {
				t.Fatal("rebuild downgraded Xray")
			}
			f.badProfile = true
			before := len(f.actions)
			if err := run(EgressUpdate, ""); err == nil || !strings.Contains(err.Error(), "rejected the private profile") {
				t.Fatalf("bad candidate profile = %v", err)
			}
			f.badProfile = false
			for _, action := range f.actions[before:] {
				if !strings.HasSuffix(action, "profile-validation") {
					t.Fatalf("invalid candidate profile changed existing resources: %v", f.actions[before:])
				}
			}
			if f.containers[stack.Proxy].ID != lastGood.ID || !isHealthy(f.containers[stack.Proxy]) {
				t.Fatal("profile preflight interrupted the running proxy")
			}

			f.failOnce = stack.Proxy
			if err := run(EgressUpdate, ""); err == nil || !strings.Contains(err.Error(), "restored the previous healthy") {
				t.Fatalf("failure should be reported with rollback: %v", err)
			}
			if f.containers[stack.Proxy].ID != lastGood.ID || !isHealthy(f.containers[stack.Proxy]) ||
				f.containers[stack.Proxy].HostConfig.Mounts[0].Source != lastGood.HostConfig.Mounts[0].Source {
				t.Fatal("rollback did not restore the previous isolated runtime")
			}
			if err := run(EgressDown, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := StackReady(t.Context(), cfg, mode, ""); err == nil {
				t.Fatal("stopped proxy accepted")
			}
			if err := run(EgressRecover, ""); err != nil || !isHealthy(f.containers[stack.Proxy]) {
				t.Fatalf("recovery = %v", err)
			}

			if err := f.ContainerStop(t.Context(), lastGood.ID, container.StopOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := f.ContainerRename(t.Context(), lastGood.ID, stack.Proxy+"-rollback"); err != nil {
				t.Fatal(err)
			}
			if err := f.NetworkDisconnect(t.Context(), client.ID, lastGood.ID, false); err != nil {
				t.Fatal(err)
			}
			component := egressComponent{stack, false}
			if _, err := component.create(t.Context(), f, lastGood.Image, lastGood.HostConfig.Mounts[0].Source); err != nil {
				t.Fatal(err)
			}
			candidate := f.containers[stack.Proxy]
			candidate.NetworkSettings.Networks[stack.ClientNetwork].NetworkID = "another-network"
			if err := run(EgressRecover, ""); err == nil || !strings.Contains(err.Error(), "wrong Docker network ID") {
				t.Fatalf("recovery accepted a foreign endpoint: %v", err)
			}
			candidate.NetworkSettings.Networks[stack.ClientNetwork].NetworkID = ""
			f.failOnce = stack.Proxy
			if err := run(EgressRecover, ""); err == nil || !strings.Contains(err.Error(), "synthetic start failure") {
				t.Fatalf("expected an interrupted restore after the client reconnect: %v", err)
			}
			if err := run(EgressRecover, ""); err != nil || f.containers[stack.Proxy].ID != lastGood.ID {
				t.Fatalf("interrupted transaction recovery = %v", err)
			}
		})
	}
}

func TestManagedStackRefusesConflictsWithoutMutations(t *testing.T) {
	t.Run("unsafe bridge", func(t *testing.T) {
		cfg, f := testStackFixture(t)
		stack := config.EgressPrimary.Stack()
		f.networks[stack.ClientNetwork] = network.Inspect{Name: stack.ClientNetwork, Driver: "bridge", Internal: false}
		err := ManageStack(t.Context(), cfg, stack.Mode, EgressUp, "", nil)
		if err == nil || !strings.Contains(err.Error(), "separate migration") || len(f.actions)+len(f.builds) != 0 {
			t.Fatalf("conflict = %v, actions %v, builds %v", err, f.actions, f.builds)
		}
	})
	t.Run("owned names are protected", func(t *testing.T) {
		cfg, f := testStackFixture(t)
		stack := config.EgressResidential.Stack()
		f.containers[stack.Proxy] = container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: "foreign"}}
		err := ManageStack(t.Context(), cfg, stack.Mode, EgressRebuild, "", nil)
		if err == nil || !strings.Contains(err.Error(), "incompatible") || len(f.actions)+len(f.builds) != 0 {
			t.Fatalf("conflict = %v, actions %v, builds %v", err, f.actions, f.builds)
		}
	})
	t.Run("missing or drifted recipe", func(t *testing.T) {
		cfg, f := testStackFixture(t)
		verifyEgressRecipe = proxyrecipe.VerifyEgress
		err := ManageStack(t.Context(), cfg, config.EgressPrimary, EgressUp, "", nil)
		if err == nil || !strings.Contains(err.Error(), "assets are missing or incompatible") || len(f.actions)+len(f.builds) != 0 {
			t.Fatalf("drift = %v, actions %v, builds %v", err, f.actions, f.builds)
		}
	})
	t.Run("private configuration", func(t *testing.T) {
		cfg, f := testStackFixture(t)
		if err := os.Chmod(filepath.Join(cfg.EgressDir(), "residential.json"), 0o644); err != nil {
			t.Fatal(err)
		}
		err := ManageStack(t.Context(), cfg, config.EgressResidential, EgressUp, "", nil)
		if err == nil || !strings.Contains(err.Error(), "0600") || len(f.actions)+len(f.builds) != 0 {
			t.Fatalf("permissions = %v, actions %v, builds %v", err, f.actions, f.builds)
		}
	})
}

func TestResidentialSnapshotKeepsPinsSeparateAndPrivate(t *testing.T) {
	cfg, _ := testStackFixture(t)
	p, err := readEgressProfile(cfg.EgressDir(), config.EgressResidential)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := stageEgressProfile(cfg.EgressDir(), config.EgressResidential, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.json", "fixed-egress.json"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !ownerPrivate(st) {
			t.Fatalf("not private: %v", err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "fixed-egress.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Relay string            `json:"relayIPv4"`
		Pins  map[string]string `json:"default"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.Relay != p.Relay ||
		result.Pins["exitIPv4"] != p.Exit || result.Pins["endpointIPv4"] != p.Endpoint ||
		strings.Contains(string(raw), "synthetic") {
		t.Fatalf("wrong isolated policy schema: %v", err)
	}
}

func TestDesktopEndpointChecks(t *testing.T) {
	_, f := testStackFixture(t)
	f.os = "Ubuntu"
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := CheckDesktopSSHAgent(ctx); err == nil {
		t.Fatal("accepted Linux engine for macOS mount")
	}
	f.os = "Docker Desktop"
	if _, err := CheckDesktopSSHAgent(ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_HOST", "ssh://fixture")
	if _, err := CheckDesktopSSHAgent(ctx); err == nil {
		t.Fatal("accepted remote Docker SSH endpoint")
	}
}

func TestProbeStackChecksTheSelectedDevPod(t *testing.T) {
	cfg, f := testStackFixture(t)
	mode := config.EgressResidential
	stack := mode.Stack()
	if err := ManageStack(t.Context(), cfg, mode, EgressUp, "", nil); err != nil {
		t.Fatal(err)
	}
	devpod := &container.Config{Labels: map[string]string{"dev.containers.id": "workspace-label", "devpod.user": "vscode"}}
	v, err := f.ContainerCreate(t.Context(), devpod, &container.HostConfig{}, &network.NetworkingConfig{
		EndpointsConfig: map[string]*network.EndpointSettings{
			stack.ClientNetwork: {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: "172.30.128.10"}},
		},
	}, nil, "workspace-container")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ContainerStart(t.Context(), v.ID, container.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	saved := egressExec
	t.Cleanup(func() { egressExec = saved })
	calls := make(map[string]int)
	resolver := "nameserver 1.1.1.1\n"
	exit := "ip=8.8.8.8\n"
	egressExec = func(_ context.Context, endpoint, id string, args ...string) ([]byte, error) {
		if endpoint != "unix:///fixture/docker.sock" {
			t.Fatal("probe changed Docker endpoint")
		}
		calls[args[0]]++
		if id == f.containers[stack.Proxy].ID && args[0] == "cat" {
			return []byte("8.8.8.8\n"), nil
		}
		if id != v.ID {
			t.Fatalf("probed foreign container %s", id)
		}
		switch args[0] {
		case "ip":
			if args[1] == "-6" {
				return nil, nil
			}
			return []byte("default via 172.30.0.2 dev eth0\n"), nil
		case "cat":
			return []byte(resolver), nil
		case "getent":
			return []byte("192.0.2.8 STREAM get.chezmoi.io\n"), nil
		case "curl":
			return []byte(exit), nil
		default:
			return nil, errors.New("unexpected probe")
		}
	}
	result, err := ProbeStack(t.Context(), cfg, mode, "workspace-label")
	if err != nil || !result.Tunneled || result.DNS != "resolved" || result.IPv6DefaultRoute != "absent" {
		t.Fatalf("probe: %+v %v", result, err)
	}
	exit = "ip=1.1.1.1\n"
	if result, err := ProbeStack(t.Context(), cfg, mode, ""); err == nil || result.Tunneled {
		t.Fatalf("wrong exit accepted: %+v %v", result, err)
	}
	before := calls["getent"]
	resolver = "nameserver 127.0.0.11\n"
	if _, err := ProbeStack(t.Context(), cfg, mode, ""); err == nil || calls["getent"] != before {
		t.Fatal("probe sent a DNS query with the Docker resolver")
	}
	f.containers["workspace-container"].NetworkSettings.Networks["foreign"] = &network.EndpointSettings{}
	before = calls["ip"]
	if _, err := ProbeStack(t.Context(), cfg, mode, ""); err == nil || calls["ip"] != before {
		t.Fatal("probe reached a dual-network container")
	}
}

func TestOwnedProxyCapsAndDownWithoutLocalAssets(t *testing.T) {
	cfg, f := testStackFixture(t)
	stack := config.EgressPrimary.Stack()
	if err := ManageStack(t.Context(), cfg, stack.Mode, EgressUp, "", nil); err != nil {
		t.Fatal(err)
	}
	proxy := f.containers[stack.Proxy]
	for _, cap := range []string{"NET_ADMIN", "CAP_NET_ADMIN"} {
		proxy.HostConfig.CapAdd = []string{cap}
		if _, err := StackReady(t.Context(), cfg, stack.Mode, ""); err != nil {
			t.Errorf("Docker capability %s: %v", cap, err)
		}
	}
	verifyEgressRecipe = proxyrecipe.VerifyEgress // empty fixture directory
	proxy.HostConfig.CapAdd = nil
	if err := ManageStack(t.Context(), cfg, stack.Mode, EgressDown, "", nil); err == nil || !proxy.State.Running {
		t.Fatalf("down accepted incompatible proxy: %v", err)
	}
	proxy.HostConfig.CapAdd = []string{"CAP_NET_ADMIN"}
	if err := ManageStack(t.Context(), cfg, stack.Mode, EgressDown, "", nil); err != nil || proxy.State.Running {
		t.Fatalf("down without recipe: %v", err)
	}
}

func TestResidentialOnlyGuardMaintenance(t *testing.T) {
	cfg, f := testStackFixture(t)
	primary := config.EgressPrimary.Stack()
	residential := config.EgressResidential.Stack()
	if err := os.Remove(filepath.Join(cfg.EgressDir(), "primary.json")); err != nil {
		t.Fatal(err)
	}
	run := func(action EgressAction) error {
		return ManageStack(t.Context(), cfg, residential.Mode, action, "", nil)
	}
	if err := run(EgressUp); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{primary.Guard, residential.Guard, residential.Proxy} {
		f.containers[name].Config.Labels[egressDigestLabel] = "old"
		_, err := StackReady(t.Context(), cfg, residential.Mode, "")
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "rebuild --mode residential") {
			t.Fatalf("stale %s was accepted or lacked a remedy: %v", name, err)
		}
		f.containers[name].Config.Labels[egressDigestLabel] = testRecipeDigest
	}
	for _, stack := range []config.Egress{primary, residential} {
		f.networks[stack.ClientNetwork].Containers["client-"+string(stack.Mode)] =
			network.EndpointResource{Name: "client-" + string(stack.Mode)}
	}
	both := []string{"client-primary", "client-residential"}
	checkClients := func(mode config.EgressMode, action EgressAction, want []string) {
		t.Helper()
		clients, err := StackConnected(t.Context(), cfg, mode, action)
		if err != nil || !slices.Equal(clients, want) {
			t.Errorf("%s %s confirmation: %v %v, want %v", mode, action, clients, err, want)
		}
	}
	checkClients(primary.Mode, EgressRecover, both)
	checkClients(primary.Mode, EgressRebuild, both)
	checkClients(residential.Mode, EgressRebuild, []string{"client-residential"})
	for _, action := range []EgressAction{EgressRebuild, EgressRecover} {
		old := f.containers[primary.Guard]
		old.Config.Labels[egressDigestLabel] = "old"
		checkClients(residential.Mode, action, both)
		if err := run(action); err != nil {
			t.Fatal(err)
		}
		if f.containers[primary.Guard].ID == old.ID || containerID(f.containers[primary.Proxy]) != "" {
			t.Fatalf("%s did not repair the shared anchor independently", action)
		}
		if _, err := StackReady(t.Context(), cfg, residential.Mode, ""); err != nil {
			t.Fatal(err)
		}
	}
	guard := f.containers[primary.Guard]
	guard.State.Health.Status = container.Unhealthy
	checkClients(residential.Mode, EgressRecover, both)
	if err := run(EgressRecover); err != nil || !isHealthy(guard) {
		t.Fatalf("recover unhealthy primary guard: %v", err)
	}
}
