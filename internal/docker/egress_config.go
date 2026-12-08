package docker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"

	"github.com/rtxnik/workspace-cli/internal/config"
)

type egressProfile struct {
	Endpoint string          `json:"endpointIPv4"`
	Exit     string          `json:"exitIPv4"`
	Relay    string          `json:"udpRelayIPv4,omitempty"`
	Outbound json.RawMessage `json:"outbound"`
}

func ownerPrivate(st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == os.Geteuid() && st.Mode().Perm()&0o077 == 0
}

func readEgressProfile(dir string, mode config.EgressMode) (egressProfile, error) {
	var profile egressProfile
	dirStat, err := os.Lstat(dir)
	if err != nil || !dirStat.IsDir() || !ownerPrivate(dirStat) {
		return profile, fmt.Errorf("create the private egress directory %s with mode 0700", dir)
	}
	path := filepath.Join(dir, string(mode)+".json")
	// Reject symlinks and special files before open, then verify the opened inode.
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || !ownerPrivate(st) {
		return profile, fmt.Errorf("%s must be a user-owned regular file with mode 0600", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return profile, fmt.Errorf("open private %s profile: %w", mode, err)
	}
	defer func() { _ = file.Close() }()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(st, actual) || !ownerPrivate(actual) || actual.Size() > 256*1024 {
		return profile, fmt.Errorf("invalid private %s profile file", mode)
	}
	dec := json.NewDecoder(file)
	dec.DisallowUnknownFields()
	if dec.Decode(&profile) != nil || !errors.Is(dec.Decode(new(any)), io.EOF) {
		return profile, fmt.Errorf("invalid private %s profile JSON", mode)
	}
	if !publicIPv4(profile.Endpoint) || !publicIPv4(profile.Exit) {
		return profile, errors.New("endpointIPv4 and exitIPv4 must be pinned public IPv4 literals")
	}
	if mode == config.EgressResidential && !publicIPv4(profile.Relay) {
		return profile, errors.New("residential udpRelayIPv4 must be a pinned public IPv4 literal")
	}
	if mode == config.EgressPrimary && profile.Relay != "" {
		return profile, errors.New("udpRelayIPv4 is only supported for residential")
	}

	var outbound struct {
		Tag            string          `json:"tag,omitempty"`
		StreamSettings json.RawMessage `json:"streamSettings,omitempty"`
		Protocol       string          `json:"protocol"`
		Settings       json.RawMessage `json:"settings"`
	}
	outboundDecoder := json.NewDecoder(bytes.NewReader(profile.Outbound))
	outboundDecoder.DisallowUnknownFields()
	if outboundDecoder.Decode(&outbound) != nil {
		return profile, errors.New("egress outbound must be an Xray outbound object")
	}
	if mode == config.EgressResidential {
		var socks struct {
			Address string `json:"address"`
			Port    int    `json:"port"`
			User    string `json:"user"`
			Pass    string `json:"pass"`
		}
		settings := json.NewDecoder(bytes.NewReader(outbound.Settings))
		settings.DisallowUnknownFields()
		if outbound.Protocol != "socks" || outbound.Tag != "" || len(outbound.StreamSettings) != 0 ||
			settings.Decode(&socks) != nil ||
			socks.Address != profile.Endpoint || socks.Port < 1 || socks.Port > 65535 || socks.User == "" || socks.Pass == "" {
			return profile, errors.New("residential outbound must specify SOCKS settings with the pinned endpoint, port, user and pass")
		}
	} else {
		if err := validatePrimaryOutbound(outbound.Protocol, outbound.Settings, outbound.StreamSettings); err != nil {
			return profile, err
		}
	}
	return profile, nil
}

func validatePrimaryOutbound(protocol string, settings, stream json.RawMessage) error {
	var transport struct {
		Network  string `json:"network"`
		Security string `json:"security"`
	}
	if json.Unmarshal(stream, &transport) != nil || transport.Network == "" {
		return errors.New("primary outbound requires Xray streamSettings and a transport")
	}
	switch protocol {
	case "vless":
		var vless struct {
			Servers []struct {
				Address string            `json:"address"`
				Port    uint16            `json:"port"`
				Users   []json.RawMessage `json:"users"`
			} `json:"vnext"`
		}
		if json.Unmarshal(settings, &vless) != nil || len(vless.Servers) != 1 ||
			vless.Servers[0].Address == "" || vless.Servers[0].Port == 0 || len(vless.Servers[0].Users) != 1 {
			return errors.New("primary VLESS needs exactly one server address, port and user")
		}
	case "hysteria":
		var hy struct {
			Version int    `json:"version"`
			Address string `json:"address"`
			Port    uint16 `json:"port"`
		}
		if json.Unmarshal(settings, &hy) != nil || hy.Version != 2 || hy.Address == "" || hy.Port == 0 ||
			transport.Network != "hysteria" || transport.Security != "tls" {
			return errors.New("primary Hysteria2 needs one fixed port and a TLS transport")
		}
	default:
		return errors.New("primary outbound must be a VLESS or Hysteria2 Xray outbound")
	}
	return nil
}

var nonPublicIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

func publicIPv4(value string) bool {
	ip, err := netip.ParseAddr(value)
	if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, excluded := range nonPublicIPv4 {
		if excluded.Contains(ip) {
			return false
		}
	}
	return true
}

// Each container gets its own read-only snapshot. Updating the source file
// cannot change the active container or the rollback candidate.
func stageEgressProfile(dir string, mode config.EgressMode, profile egressProfile) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(dir, ".runtime-"+string(mode)+"-")
	if err != nil {
		return "", err
	}
	policy := map[string]any{"default": map[string]string{
		"endpointIPv4": profile.Endpoint, "exitIPv4": profile.Exit,
	}}
	payload := map[string]any{"outbounds": []json.RawMessage{profile.Outbound}}
	if mode == config.EgressResidential {
		policy["relayIPv4"] = profile.Relay
		payload = map[string]any{"outbound": profile.Outbound}
	}
	for name, value := range map[string]any{"fixed-egress.json": policy, "config.json": payload} {
		data, err := json.Marshal(value)
		if err == nil {
			err = os.WriteFile(filepath.Join(stage, name), data, 0o600)
		}
		if err != nil {
			_ = os.RemoveAll(stage)
			return "", fmt.Errorf("write private egress runtime snapshot: %w", err)
		}
	}
	return stage, nil
}
