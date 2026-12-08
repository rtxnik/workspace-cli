package cmd

import (
	"strings"
	"testing"
)

func TestProxyDownRejectsPositionalMode(t *testing.T) {
	code, _, stderr := runStreamsChild(t, newStreamsFixture(t), streamsRow{args: []string{"proxy", "down", "residential", "--force"}})
	if code == 0 || !strings.Contains(stderr, "--mode residential") {
		t.Fatalf("exit=%d, stderr=%q", code, stderr)
	}
}
