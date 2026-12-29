package recordinghost

import (
	"os"
	"testing"
)

// TestMain re-executes this test binary as the child program of the bridge and
// credential tests. Every other invocation runs the suite.
func TestMain(m *testing.M) {
	switch os.Getenv("PERSONA_TEST_PLUGIN") {
	case "audioclient":
		serveAudioClientForTest()
		os.Exit(0)
	case "credential":
		serveCredentialChildForTest()
		os.Exit(0)
	}
	os.Exit(m.Run())
}
