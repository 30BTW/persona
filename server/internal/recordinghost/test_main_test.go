package recordinghost

import (
	"os"
	"testing"
)

// TestMain re-executes this test binary as the audioclient child used by the
// dual-process bridge test. Every other invocation runs the suite.
func TestMain(m *testing.M) {
	if os.Getenv("PERSONA_TEST_PLUGIN") == "audioclient" {
		serveAudioClientForTest()
		os.Exit(0)
	}
	os.Exit(m.Run())
}
