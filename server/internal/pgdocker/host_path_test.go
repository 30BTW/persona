package pgdocker

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestHostPath(t *testing.T) {
	here := t.TempDir()
	closed := filepath.Join(here, "pgsql", "data")
	if err := os.MkdirAll(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(closed), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(closed), 0o700) })
	const volume = "/var/lib/postgresql\n/var/lib/docker/volumes/persona-pgdata/_data\n/etc/extra\n/srv/extra\n\n"
	for _, tc := range []struct {
		name, url, dir string
		names, mounts  string // what docker answers; names "!": docker does not
		want           string
	}{
		{"in a container here", "postgres://persona:pw@127.0.0.1:18661/persona?sslmode=disable", "/var/lib/postgresql/18/docker", "persona-postgres\n", volume, "/var/lib/docker/volumes/persona-pgdata/_data/18/docker"},
		{"the mount itself", "postgres://localhost:18661/persona", "/var/lib/postgresql", "db\n", volume, "/var/lib/docker/volumes/persona-pgdata/_data"},
		{"inside the container only", "postgres://127.0.0.1:18661/persona", "/var/lib/postgresql-other/data", "db\n", volume, ""},
		{"two containers", "postgres://127.0.0.1:18661/persona", "/var/lib/postgresql/18/docker", "a\nb\n", volume, ""},
		{"runs here on its own", "postgres://127.0.0.1/persona", here, "", "", here},
		{"here, and no docker", "postgres://[::1]:5432/persona", here, "!", "", here},
		{"closed to this user", "postgres://127.0.0.1:5432/persona", closed, "", "", closed},
		{"closed, and docker does not say", "postgres://127.0.0.1:5432/persona", closed, "!", "", ""},
		{"a directory that is not here", "postgres://127.0.0.1:5432/persona", here + "/gone", "!", "", ""},
		{"on another computer", "postgres://db.example:5432/persona", here, "", "", ""},
		{"sent elsewhere by the query", "postgres://127.0.0.1:5432/persona?host=db.example", here, "", "", ""},
		{"no directory told", "postgres://127.0.0.1:5432/persona", "", "", "", ""},
	} {
		if tc.dir == closed && (os.Getuid() == 0 || runtime.GOOS == "windows") {
			continue // nothing is closed to this user
		}
		run := func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
			switch {
			case tc.names == "!":
				return []byte("not found"), errors.New("exit status 127")
			case name == "docker" && args[0] == "ps":
				if want := map[bool]string{true: "publish=18661", false: "publish=5432"}[strings.Contains(tc.url, ":18661")]; args[2] != want {
					t.Errorf("%s: asked docker for %q, want %q", tc.name, args[2], want)
				}
				return []byte(tc.names), nil
			case name == "docker" && args[0] == "inspect":
				return []byte(tc.mounts), nil
			}
			t.Fatalf("%s: ran %s %v", tc.name, name, args)
			return nil, nil
		}
		if got, ok := HostPath(t.Context(), run, tc.url, tc.dir); got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", tc.name, got, ok, tc.want)
		}
	}
}

func TestThroughMountsNormalizationAndSpecificity(t *testing.T) {
	cases := []struct {
		name   string
		mounts []string
		dir    string
		want   string
		ok     bool
	}{
		{
			name:   "trailing slash on mount destination matches exact dir",
			mounts: []string{"/var/lib/postgresql/", "/host/pgdata"},
			dir:    "/var/lib/postgresql",
			want:   filepath.Join("/host/pgdata"),
			ok:     true,
		},
		{
			name:   "trailing slash on mount destination beats root mount",
			mounts: []string{"/", "/host/root", "/var/lib/postgresql/", "/host/pgdata"},
			dir:    "/var/lib/postgresql",
			want:   filepath.Join("/host/pgdata"),
			ok:     true,
		},
		{
			name:   "redundant slashes do not inflate mount specificity",
			mounts: []string{"/var/lib/postgresql////", "/host/parent", "/var/lib/postgresql/18", "/host/v18"},
			dir:    "/var/lib/postgresql/18/docker",
			want:   filepath.Join("/host/v18", "docker"),
			ok:     true,
		},
		{
			name:   "redundant slashes after deeper mount still keep deeper mount",
			mounts: []string{"/var/lib/postgresql/18", "/host/v18", "/var/lib/postgresql////", "/host/parent"},
			dir:    "/var/lib/postgresql/18/docker",
			want:   filepath.Join("/host/v18", "docker"),
			ok:     true,
		},
		{
			name:   "non-canonical target dir matches normalized mount",
			mounts: []string{"/var/lib/postgresql/18", "/host/v18"},
			dir:    "/var/lib/postgresql//18/tmp/../docker/",
			want:   filepath.Join("/host/v18", "docker"),
			ok:     true,
		},
		{
			name:   "root mount matches root and nested dir",
			mounts: []string{"///", "/host/root"},
			dir:    "/var/lib/postgresql/",
			want:   filepath.Join("/host/root", "var", "lib", "postgresql"),
			ok:     true,
		},
		{
			name:   "root mount matches root dir itself",
			mounts: []string{"/", "/host/root"},
			dir:    "/",
			want:   filepath.Join("/host/root"),
			ok:     true,
		},
		{
			name:   "sibling prefix does not match mount with trailing slash",
			mounts: []string{"/var/lib/postgresql/", "/host/pgdata"},
			dir:    "/var/lib/postgresql-other/data",
			want:   "",
			ok:     false,
		},
		{
			name:   "non-absolute container paths are ignored",
			mounts: []string{"var/lib/postgresql", "/host/pgdata"},
			dir:    "var/lib/postgresql/data",
			want:   "",
			ok:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := throughMounts(tc.mounts, tc.dir)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("throughMounts(%q, %q) = (%q, %v); want (%q, %v)", tc.mounts, tc.dir, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestRapidThroughMountsNormalization(t *testing.T) {
	segGen := rapid.StringMatching(`[a-z0-9]{1,6}`)
	slashNoise := func(rt *rapid.T, clean string, label string) string {
		parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
		var b strings.Builder
		b.WriteString(strings.Repeat("/", rapid.IntRange(1, 3).Draw(rt, label+"_lead")))
		for i, p := range parts {
			if p == "" {
				continue
			}
			if rapid.Bool().Draw(rt, label+"_dot") {
				b.WriteString("./")
			}
			b.WriteString(p)
			if i+1 < len(parts) {
				b.WriteString(strings.Repeat("/", rapid.IntRange(1, 3).Draw(rt, label+"_sep")))
			}
		}
		b.WriteString(strings.Repeat("/", rapid.IntRange(0, 3).Draw(rt, label+"_trail")))
		return b.String()
	}

	rapid.Check(t, func(rt *rapid.T) {
		nMounts := rapid.IntRange(1, 5).Draw(rt, "n_mounts")
		cleanMounts := make([]string, 0, nMounts*2)
		noisyMounts := make([]string, 0, nMounts*2)
		for i := range nMounts {
			depth := rapid.IntRange(0, 3).Draw(rt, "depth")
			segs := make([]string, depth)
			for j := range segs {
				segs[j] = segGen.Draw(rt, "mseg")
			}
			cleanAt := "/" + strings.Join(segs, "/")
			outside := filepath.Join("/host", segGen.Draw(rt, "host"))
			cleanMounts = append(cleanMounts, cleanAt, outside)
			noisyMounts = append(noisyMounts, slashNoise(rt, cleanAt, "at"), outside)
			_ = i
		}
		dirDepth := rapid.IntRange(0, 4).Draw(rt, "dir_depth")
		dirSegs := make([]string, dirDepth)
		for j := range dirSegs {
			dirSegs[j] = segGen.Draw(rt, "dseg")
		}
		cleanDir := "/" + strings.Join(dirSegs, "/")
		noisyDir := slashNoise(rt, cleanDir, "dir")

		gotNoisy, okNoisy := throughMounts(noisyMounts, noisyDir)
		gotClean, okClean := throughMounts(cleanMounts, cleanDir)
		if okNoisy != okClean || gotNoisy != gotClean {
			rt.Fatalf("noisy (%q, %v) != clean (%q, %v) for mounts=%q dir=%q",
				gotNoisy, okNoisy, gotClean, okClean, noisyMounts, noisyDir)
		}

		// Verify against reference longest-cleaned-prefix oracle.
		wantInside, wantOutside := "", ""
		for i := 0; i+1 < len(cleanMounts); i += 2 {
			at, from := path.Clean(cleanMounts[i]), cleanMounts[i+1]
			if len(at) < len(wantInside) {
				continue
			}
			if cleanDir == at || strings.HasPrefix(cleanDir, strings.TrimSuffix(at, "/")+"/") {
				wantInside, wantOutside = at, from
			}
		}
		if wantInside == "" {
			if okClean {
				rt.Fatalf("unexpected match %q for mounts=%q dir=%q", gotClean, cleanMounts, cleanDir)
			}
			return
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(cleanDir, wantInside), "/")
		want := filepath.Join(wantOutside, filepath.FromSlash(rel))
		if !okClean || gotClean != want {
			rt.Fatalf("got (%q, %v), want (%q, true)", gotClean, okClean, want)
		}
	})
}
