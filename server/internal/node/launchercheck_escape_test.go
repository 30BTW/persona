//go:build !node_shard || node_launcher

package node

import (
	"strings"
	"testing"
)

// An address the escapes wrapped must still be redacted from the check output.
func TestCheckOutputRedactsInsideEscapes(t *testing.T) {
	got := checkOutput("Error: failed to reach \x1b[32mhttps://gateway.test:8080/v1\x1b[0m from \x1b[33m203.0.113.7:443\x1b[0m")
	if strings.Contains(got, "gateway.test") || strings.Contains(got, "203.0.113.7") {
		t.Fatalf("address left in %q", got)
	}
	if !strings.Contains(got, "<url>") || !strings.Contains(got, "<ip>") {
		t.Fatalf("address not redacted in %q", got)
	}
}
