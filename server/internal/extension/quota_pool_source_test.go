package extension

import (
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The contract cannot import this package, so it repeats the manifest's ID rule for a launcher group's quota source:
// every extension and contribution the manifest admits can be bound, and nothing else.
func TestQuotaPoolSourceFollowsManifestIDs(t *testing.T) {
	for _, id := range []string{"a", "0", "example-usage", "team_pool", "a-", strings.Repeat("z", 32),
		"", "-a", "_a", "A", "a.b", "a b", "a/b", "a:b", "é", "a\n", strings.Repeat("z", 33)} {
		for _, source := range []string{"extension:" + id + "/pool", "extension:example/" + id} {
			if got := (assistantwire.GatewayQuotaPool{Source: source, Provider: "claude"}).Valid(); got != ValidID(id) {
				t.Errorf("source %q valid = %v, manifest ID %q valid = %v", source, got, id, ValidID(id))
			}
		}
	}
}

// For any text after "extension:", the source is valid exactly when it is two manifest IDs around one slash. Each
// subtest draws one shape of input, so valid, nearly valid and arbitrary sources are all generated on every run.
func TestQuotaPoolSourceMatchesManifestIDsProperty(t *testing.T) {
	const first, rest = "abcxyz0189", "abcxyz0189_-"
	runeOf := func(chars string) *rapid.Generator[rune] { return rapid.SampledFrom([]rune(chars)) }
	// idOf draws the manifest's characters at a length of its own: rapid seldom reaches the limit by itself.
	idOf := func(lengths *rapid.Generator[int]) *rapid.Generator[string] {
		return rapid.Custom(func(t *rapid.T) string {
			n := lengths.Draw(t, "length")
			return string(runeOf(first).Draw(t, "first")) + rapid.StringOfN(runeOf(rest), n-1, n-1, -1).Draw(t, "rest")
		})
	}
	valid := idOf(rapid.OneOf(rapid.IntRange(1, 32), rapid.SampledFrom([]int{1, 31, 32})))
	long := idOf(rapid.OneOf(rapid.Just(33), rapid.IntRange(33, 140)))
	// spoiled is a valid ID with one rune put in: a separator, white space, an upper-case letter or any Unicode.
	spoiled := rapid.Custom(func(t *rapid.T) string {
		id := valid.Draw(t, "id")
		at := rapid.IntRange(0, len(id)).Draw(t, "at")
		r := rapid.OneOf(runeOf("/:._- \t\n\x00AZé"), rapid.Rune()).Draw(t, "rune")
		return id[:at] + string(r) + id[at:]
	})
	part := rapid.OneOf(valid, long, spoiled, rapid.Just(""), rapid.String())
	joined := func(a, b *rapid.Generator[string], separator *rapid.Generator[string]) *rapid.Generator[string] {
		return rapid.Custom(func(t *rapid.T) string {
			return a.Draw(t, "extension") + separator.Draw(t, "separator") + b.Draw(t, "contribution")
		})
	}
	slash := rapid.Just("/")
	for _, shape := range []struct {
		name  string
		tails *rapid.Generator[string]
	}{
		{"two IDs", joined(valid, valid, slash)},
		{"extension too long", joined(long, valid, slash)},
		{"contribution too long", joined(valid, long, slash)},
		{"extension spoiled", joined(spoiled, valid, slash)},
		{"contribution spoiled", joined(valid, spoiled, slash)},
		{"other separator", joined(valid, valid, rapid.OneOf(rapid.SampledFrom([]string{"", "//", ":", "/ ", " /", "\\", "∕"}), rapid.String()))},
		{"any parts", joined(part, part, slash)},
		{"any text", rapid.String()},
		{"any bytes", rapid.Custom(func(t *rapid.T) string { return string(rapid.SliceOf(rapid.Byte()).Draw(t, "bytes")) })},
	} {
		t.Run(shape.name, func(t *testing.T) {
			rapid.Check(t, func(t *rapid.T) {
				tail := shape.tails.Draw(t, "tail")
				extension, contribution, found := strings.Cut(tail, "/")
				want := found && ValidID(extension) && ValidID(contribution)
				if got := (assistantwire.GatewayQuotaPool{Source: "extension:" + tail, Provider: "claude"}).Valid(); got != want {
					t.Fatalf("source %q valid = %v, want %v", "extension:"+tail, got, want)
				}
			})
		})
	}
}
