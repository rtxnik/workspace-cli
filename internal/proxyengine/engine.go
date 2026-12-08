// Package proxyengine validates stored profiles and probes tunnel connectivity.
package proxyengine

import "github.com/rtxnik/workspace-cli/internal/config"

// Engine validates a stored profile and probes live tunnel connectivity.
type Engine interface {
	// Validate checks an already-written profile by name against the backend
	// (xray run -test today), delegating to the active backend.
	Validate(cfg config.Config, profileName string) error
	// Probe performs a live tunnel-connectivity check by comparing the host's
	// direct egress IP with the proxied egress IP reported by the container.
	// Returns a ProbeResult with Tunneled=true only when both IPs are non-empty
	// and different, proving that traffic exits via the tunnel endpoint.
	Probe(cfg config.Config) (ProbeResult, error)
}

// Default returns the engine for the only backend wired today (xray-core).
// Callers depend on Engine, not the concrete type, so swapping the default is
// a one-line change once a second backend exists.
func Default() Engine { return &XrayEngine{} }
