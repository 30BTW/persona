package peer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/dialogwire"
)

// The transcript notice parser names the same three hold causes the on-screen dialog shows, accepts the
// Persona-signed notice the fake inbox writes, and ignores a notice signed by another peer or an unrelated line.
func TestPeerHeldNoticeCause(t *testing.T) {
	cases := []struct {
		name    string
		content string // the system notice's Content (JSON-encoded as a transcript line)
		raw     string // when set, the exact transcript line instead of a {"type":"system",...} envelope
		want    dialogwire.HeldCause
		wantOK  bool
	}{
		{"generic review line", "Held peer message — from an unidentified session [verified pid 1] (peer claims name: Persona); preview: «x» — not delivered to Claude (1 held). Review it below.", "", "", true},
		{"no mode asserted", "Held peer message — from Release lead (peer claims name: Persona); The sender did not attest its permission mode, and this session bypasses prompts. Review it below.", "", dialogwire.HeldNoMode, true},
		{"mode mismatch", "Held peer message — from Release lead (peer claims name: Persona); The sending session's permission mode class doesn't match this session's. Review it below.", "", dialogwire.HeldMismatch, true},
		{"setting hold", `Held peer message — from Release lead (peer claims name: Persona); This project sets "crossSessionInbound" to "hold".`, "", dialogwire.HeldSetting, true},
		{"other peer signature", "Held peer message — from someone (peer claims name: Other); The sender did not attest its permission mode.", "", dialogwire.HeldNoMode, false},
		{"unrelated system line", "", `{"type":"system","content":"something else"}`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			line := tc.raw
			if line == "" {
				b, err := json.Marshal(map[string]string{"type": "system", "content": tc.content})
				if err != nil {
					t.Fatal(err)
				}
				line = string(b)
			}
			if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got, ok := HeldNotice(path, 0)
			if ok != tc.wantOK {
				t.Fatalf("ok=%v want %v (cause %q)", ok, tc.wantOK, got)
			}
			if ok && got != tc.want {
				t.Fatalf("cause=%q want %q", got, tc.want)
			}
		})
	}
}
