package commandgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDurableExecutionNumberSpellingKeepsFingerprintBytes(t *testing.T) {
	const want = `{"machine":"m1","session":"s1","cwd":"","kind":"permission","tool":"example_write","input":{"nested":{"per_page":9e2},"number":1e1}}`
	for name, input := range map[string]string{
		"stored canonical": `{"number":1e1,"nested":{"per_page":9e2}}`,
		"execution plain":  `{"number":10,"nested":{"per_page":900}}`,
	} {
		got, err := Fingerprint(proto.Interaction{
			MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission,
			ToolName: "example_write", ToolInput: []byte(input),
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want {
			t.Errorf("%s fingerprint changed:\n got %s\nwant %s", name, got, want)
		}
	}
}
