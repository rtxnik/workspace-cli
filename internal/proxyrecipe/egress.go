package proxyrecipe

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
)

//go:embed egress.lock
var egressLockRaw []byte

func VerifyEgress(profilesDir string) (Result, error) {
	var pin Pinned
	if err := json.Unmarshal(egressLockRaw, &pin); err != nil {
		return Result{}, fmt.Errorf("parse isolated egress recipe: %w", err)
	}
	return verify(pin, filepath.Join(profilesDir, "proxy"))
}
