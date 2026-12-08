package xray

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rtxnik/workspace-cli/internal/config"
	"github.com/rtxnik/workspace-cli/internal/fsutil"
	"github.com/rtxnik/workspace-cli/internal/output"
)

// RegenerateProfile refreshes the routing rules in <name>.json from the
// currently-active profile (D-05 drift fix). Symlink is NOT touched.
// Refuses to operate (no-op + Info) if <name> is the active profile —
// copying routing from itself is a tautology and the operator likely meant
// a different target.
func RegenerateProfile(cfg config.Config, name string) error {
	if err := ValidateProfileName(name); err != nil {
		return err
	}

	active, err := ReadActiveProfileName(cfg)
	if err != nil {
		return fmt.Errorf("read active profile: %w", err)
	}
	if active == name {
		output.Info(fmt.Sprintf("Profile %q is the currently-active profile; regenerate is a no-op (it would copy routing from itself).", name))
		return nil
	}

	// Load the target's ORIGINAL bytes; regenerate owns only the routing key,
	// so every other top-level section the operator hand-added (dns, api,
	// policy, stats, transport, …) is preserved byte-for-byte. Squeezing the
	// target through the fixed XrayConfig struct here would silently delete
	// them.
	targetPath := filepath.Join(cfg.XrayProfilesDir, name+".json")
	targetData, err := os.ReadFile(targetPath)
	if err != nil {
		return fmt.Errorf("read target profile %q: %w", name, err)
	}

	out, err := copyProfileRouting(cfg.XrayConfig, targetData)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFile(targetPath, out, 0o600); err != nil {
		return fmt.Errorf("write regenerated profile: %w", err)
	}
	output.Success(fmt.Sprintf("Profile %q routing refreshed from active profile %q", name, active))
	return nil
}

// Copy the entire routing object, including fields unknown to ws. When the
// source has no routing, remove the target's routing as well.
func copyProfileRouting(activePath string, target []byte) ([]byte, error) {
	data, err := os.ReadFile(activePath)
	if err != nil {
		return nil, fmt.Errorf("read active profile %q: %w", activePath, err)
	}
	var source map[string]json.RawMessage
	if err := json.Unmarshal(data, &source); err != nil {
		return nil, fmt.Errorf("parse active profile %q: %w", activePath, err)
	}
	if source == nil {
		return nil, fmt.Errorf("active profile %q must be a JSON object", activePath)
	}
	out, err := applyOwnedKeys(target, map[string]json.RawMessage{"routing": source["routing"]})
	if err != nil {
		return nil, fmt.Errorf("parse target profile: %w", err)
	}
	return out, nil
}
