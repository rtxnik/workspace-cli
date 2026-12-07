package config

import (
	"fmt"
	"os"
	"path/filepath"
)

type EgressMode string

const (
	EgressNone        EgressMode = ""
	EgressPrimary     EgressMode = "primary"
	EgressResidential EgressMode = "residential"
)

type Egress struct {
	Mode          EgressMode
	ClientNetwork string
	ClientSubnet  string
	ClientPool    string
	ClientBridge  string
	ClientGateway string
	ProxyIP       string
	UplinkNetwork string
	UplinkSubnet  string
	UplinkGateway string
	Proxy         string
	Guard         string
}

func (mode EgressMode) Stack() Egress {
	if mode == EgressResidential {
		return Egress{mode, "ws-residential", "172.30.0.0/16", "172.30.128.0/17", "br-ws-resid", "172.30.0.1", "172.30.0.2",
			"ws-residential-egress", "172.31.0.0/24", "172.31.0.1", "dev-proxy-residential", "dev-network-guard-residential"}
	}
	return Egress{EgressPrimary, "ws-proxy", "172.28.0.0/16", "172.28.128.0/17", "br-ws-isolated", "172.28.0.1", "172.28.0.2",
		"ws-egress", "172.29.0.0/24", "172.29.0.1", "dev-proxy", "dev-network-guard"}
}

func ParseEgressMode(value string) (EgressMode, error) {
	mode := EgressMode(value)
	if mode != EgressPrimary && mode != EgressResidential {
		return EgressNone, fmt.Errorf("invalid proxy mode %q (use primary or residential)", value)
	}
	return mode, nil
}

func (cfg Config) EgressDir() string {
	home, _ := os.UserHomeDir()
	return envOr("WS_EGRESS_DIR", filepath.Join(home, ".config", "ws", "egress"))
}
