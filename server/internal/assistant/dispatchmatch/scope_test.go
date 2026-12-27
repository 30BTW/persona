package dispatchmatch

import (
	"path"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestDirsOverlapCrossPlatform(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want bool
	}{
		{name: "posix equal", a: "/code/app", b: "/code/app", want: true},
		{name: "posix trailing slash", a: "/code/app/", b: "/code/app", want: true},
		{name: "posix nested", a: "/code/app", b: "/code/app/sub", want: true},
		{name: "posix uncleaned dotdot", a: "/code/app/sub/..", b: "/code/app", want: true},
		{name: "posix dotdot avoids false sibling overlap", a: "/code/app/../other", b: "/code/app", want: false},
		{name: "posix double slash", a: "/code//app/sub", b: "/code/app", want: true},
		{name: "posix root and child", a: "/", b: "/code/app", want: true},
		{name: "posix sibling prefix", a: "/code/app", b: "/code/app2", want: false},
		{name: "windows backslash nested", a: `C:\code\app`, b: `C:\code\app\sub`, want: true},
		{name: "windows trailing backslash", a: `C:\code\app\`, b: `C:\code\app`, want: true},
		{name: "windows mixed slash and case", a: `C:\Code\App`, b: `c:/code/app/sub`, want: true},
		{name: "windows dotdot", a: `C:\code\app\sub\..`, b: `c:\code\app`, want: true},
		{name: "windows sibling prefix", a: `C:\code\app`, b: `C:\code\app2`, want: false},
		{name: "windows different drives", a: `C:\code\app`, b: `D:\code\app`, want: false},
		{name: "windows drive root and child", a: `C:\`, b: `c:\code\app`, want: true},
		{name: "windows unc nested and case", a: `\\server\share\repo`, b: `\\SERVER\SHARE\repo\sub`, want: true},
		{name: "windows unc share sibling", a: `\\server\share`, b: `\\server\share2`, want: false},
		{name: "windows vs posix", a: `C:\code\app`, b: `/code/app`, want: false},
		{name: "empty path", a: "", b: `C:\code\app`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DirsOverlap(tc.a, tc.b); got != tc.want {
				t.Fatalf("DirsOverlap(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
			if got := DirsOverlap(tc.b, tc.a); got != tc.want {
				t.Fatalf("DirsOverlap(%q, %q) = %v, want %v (symmetry)", tc.b, tc.a, got, tc.want)
			}
		})
	}
}

func TestEffectiveScopeMatchesWindowsCrossPlatform(t *testing.T) {
	isHost := func(_, dir string) bool { return HostDir(dir, `C:\Users\Alice`, "") }
	sameMachine := func(a, b string) bool { return a == b }
	noRepo := func(_, _ string) string { return "" }

	t.Run("windows slash and trailing separator variants match", func(t *testing.T) {
		agents := []Location{NewLocation("win1", `C:\Users\Alice\Repo\`)}
		if !EffectiveScopeMatches("win1", `c:/users/alice/repo/sub/..`, "", "", "", false, true, agents, isHost, sameMachine, noRepo) {
			t.Fatal("expected Windows directory variants to match")
		}
	})

	t.Run("windows UNC variants match", func(t *testing.T) {
		agents := []Location{NewLocation("win1", `\\fileserver\team\repo\`)}
		if !EffectiveScopeMatches("win1", `\\FILESERVER\Team\repo\sub\..`, "", "", "", false, true, agents, isHost, sameMachine, noRepo) {
			t.Fatal("expected Windows UNC directory variants to match")
		}
	})

	t.Run("cachedRepo lookup preserves NodeClean casing for Windows paths", func(t *testing.T) {
		// Mirrors planproposal.TaskDirCacheKey which keys on proto.NodeClean(dir).
		cache := map[string]string{
			"win1\x00" + proto.NodeClean(`C:\Users\Alice\Repo\sub`): `C:\Users\Alice\Repo`,
			"win1\x00" + proto.NodeClean(`C:\Users\Alice\Repo`):     `C:\Users\Alice\Repo`,
		}
		cachedRepo := func(machine, dir string) string {
			return cache[machine+"\x00"+proto.NodeClean(dir)]
		}
		agents := []Location{NewLocation("win1", `C:\Users\Alice\Repo\sub\`)}
		if !EffectiveScopeMatches("win1", `C:\Users\Alice\Repo`, "", "", "", false, true, agents, isHost, sameMachine, cachedRepo) {
			t.Fatal("expected Windows repo cache lookup to preserve original casing and match")
		}
	})

	t.Run("mixed-case Windows scratch folder matches scratch rule", func(t *testing.T) {
		agents := []Location{NewLocation("win1", `C:/Users/Alice/.persona/Scratch/todo_123`)}
		if !EffectiveScopeMatches("win1", `C:\Users\Alice\.persona\SCRATCH\todo_456`, "", "proj", "proj", false, true, agents, isHost, sameMachine, noRepo) {
			t.Fatal("expected mixed-case Windows scratch folders to match on project + origin")
		}
	})

	t.Run("worker matches across Windows slash and trailing separator variants", func(t *testing.T) {
		a := NewWorker("parent", "win1", `C:\Users\Alice\Repo\`, "proj").WithBrief("Fix", "Do it", "", nil)
		b := NewWorker("parent", "win1", `c:/users/alice/repo/sub/..`, "proj").WithBrief("Fix", "Do it", "", nil)
		if ids := UniqueCoverage([]Worker{a}, map[string]Worker{"todo_1": b}); len(ids) != 1 || ids[0] != "todo_1" {
			t.Fatalf("UniqueCoverage = %v, want [todo_1]", ids)
		}
	})
}

func TestRapidDispatchMatchPathNormalization(t *testing.T) {
	segGen := rapid.StringMatching(`[A-Za-z0-9_-]{1,6}`)
	rapid.Check(t, func(rt *rapid.T) {
		depth := rapid.IntRange(1, 3).Draw(rt, "depth")
		segs := make([]string, depth)
		for i := range segs {
			segs[i] = segGen.Draw(rt, "seg")
		}
		extra := segGen.Draw(rt, "extra")

		if rapid.Bool().Draw(rt, "windows") {
			drive := rapid.SampledFrom([]string{"C", "c", "D", "d"}).Draw(rt, "drive")
			a := drive + `:\` + strings.Join(segs, `\`) + `\`
			b := strings.ToLower(drive) + `:/` + strings.ToUpper(strings.Join(segs, `/`)) + `/tmp/..`
			child := drive + `:\` + strings.Join(segs, `\`) + `\` + extra
			sibling := drive + `:\` + strings.Join(segs, `\`) + "x"

			if cleanScopePath(a) != cleanScopePath(b) {
				rt.Fatalf("cleanScopePath(%q) = %q != cleanScopePath(%q) = %q", a, cleanScopePath(a), b, cleanScopePath(b))
			}
			if !DirsOverlap(a, b) || !DirsOverlap(a, child) || !DirsOverlap(child, b) {
				rt.Fatalf("expected overlap among %q, %q, %q", a, b, child)
			}
			if DirsOverlap(a, sibling) {
				rt.Fatalf("unexpected overlap between %q and sibling %q", a, sibling)
			}
			return
		}

		base := "/" + path.Join(segs...)
		noisy := "//" + strings.Join(segs, "//") + "/tmp/../"
		child := base + "/" + extra
		sibling := base + "x"
		if cleanScopePath(base) != cleanScopePath(noisy) {
			rt.Fatalf("cleanScopePath(%q) != cleanScopePath(%q)", base, noisy)
		}
		if !DirsOverlap(base, noisy) || !DirsOverlap(base, child) || !DirsOverlap(child, noisy) {
			rt.Fatalf("expected overlap among %q, %q, %q", base, noisy, child)
		}
		if DirsOverlap(base, sibling) {
			rt.Fatalf("unexpected overlap between %q and sibling %q", base, sibling)
		}
	})
}
