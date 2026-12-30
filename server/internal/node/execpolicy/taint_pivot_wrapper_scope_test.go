package execpolicy

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func checkEnvOperands(t interface{ Fatalf(string, ...any) }, prefix []string, args []string) {
	scope := newShellVarScope(scopeTestCwd, "/home/example")
	initialBindings := len(scope.dirs.frames[0].bindings.values)
	in := &taintShellInspector{}
	var words []shellWord
	for _, arg := range append(slices.Clone(prefix), args...) {
		words = append(words, shellWord{text: arg})
	}
	got, split, inShell := in.stripCommandWrappers(words, scope)
	if !slices.EqualFunc(got, args, func(word shellWord, arg string) bool { return word.text == arg }) || split != "" || inShell {
		t.Fatalf("wrapper did not forward command and arguments: got %+v, split %q, inShell %v; want %q", got, split, inShell, args)
	}
	frame := scope.dirs.frames[0]
	if value, ok := frame.literalValue("LABEL"); !ok || value != "sample" {
		t.Fatalf("shell-compatible binding = %q (known=%v), want sample", value, ok)
	}
	if len(frame.bindings.values) != initialBindings+1 {
		t.Fatalf("env-only names entered the shell bindings: %v", frame.bindings.values)
	}
}

func TestTaintPivotEnvOperands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix []string
	}{
		{"shell name", []string{"env", "LABEL=sample"}},
		{"env name", []string{"env", "DOC-TITLE=first=second", "LABEL=sample"}},
		{"after option terminator", []string{"env", "--", "DOC-TITLE=", "LABEL=sample"}},
		{"option-like env name", []string{"env", "--", "-LABEL=other", "LABEL=sample"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkEnvOperands(t, tc.prefix, []string{"printf", "%s", "argument=value"})
		})
	}
}

func TestRapidTaintPivotEnvOperands(t *testing.T) {
	checks := 0
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfN(rapid.SampledFrom([]string{"DOC-TITLE", "doc.title", "9LABEL"}), 1, 6).Draw(t, "names")
		prefix := []string{"env"}
		if rapid.Bool().Draw(t, "option terminator") {
			prefix = append(prefix, "--")
		}
		for _, name := range names {
			value := rapid.SampledFrom([]string{"", "sample", "sample=value"}).Draw(t, "value")
			prefix = append(prefix, name+"="+value)
		}
		prefix = append(prefix, "LABEL=sample")
		checkEnvOperands(t, prefix, []string{"printf", "%s", "argument=value"})
		checks++
	})
	if checks == 0 {
		t.Fatal("rapid executed no env operand checks")
	}
}

func TestTaintPivotTemporaryDirectoryBinding(t *testing.T) {
	for _, tc := range []struct {
		name string
		init string
		want shellWordVariant
		set  bool
	}{
		{"explicit unset", `unset PWD; `, shellWordVariant{dynamic: true}, true},
		{"explicit unknown", `PWD="$UNRESOLVED"; `, shellWordVariant{unknownDir: true}, true},
		{"explicit path", `PWD=/workspace/other; `, shellWordVariant{text: "/workspace/other"}, true},
		{"implicit path", ``, shellWordVariant{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, scope := inspectTestScope(tc.init + `PWD=/tmp eval :`)
			if in.budgetHit || len(scope.dirs.frames) != 1 {
				t.Fatalf("expected completed analysis with one frame, got %d (budget hit=%v)", len(scope.dirs.frames), in.budgetHit)
			}
			frame := scope.dirs.frames[0]
			if got, ok := frame.binding("PWD"); got != tc.want || ok != tc.set {
				t.Fatalf("restored PWD binding = %+v (present=%v), want %+v (present=%v)", got, ok, tc.want, tc.set)
			}
			if tc.want.dynamic {
				if _, known := frame.value("PWD"); known {
					t.Fatal("explicitly unset PWD must not fall back to the working directory")
				}
				checkScopeValues(t, scope, `"$PWD"`, "")
			}
		})
	}
	t.Run("implicit value is saved across a directory change", func(t *testing.T) {
		in, scope := inspectTestScope(`PWD=/tmp eval 'cd ./out'`)
		if in.budgetHit || !slices.ContainsFunc(scope.dirs.frames, func(frame shellDirFrame) bool {
			return frame.cwd.path == scopeTestCwd+"/out"
		}) {
			t.Fatal("expected the directory change to be analyzed")
		}
		checkScopeValues(t, scope, `"$PWD"`, scopeTestCwd)
	})
	t.Run("implicit directory can still be used", func(t *testing.T) {
		if match := InspectTaintPivotBash(scopeTestCwd, `PWD=/tmp eval :; rm -rf "$PWD/build-output"`); match.Matched() {
			t.Fatalf("workspace cleanup was blocked: %+v", match)
		}
	})
}

func TestTaintPivotUnsetDirectoryExpansion(t *testing.T) {
	in, scope := inspectTestScope(`unset OLDPWD`)
	target := scopeWord(t, scope, `"$OLDPWD/"`)
	if !in.isDestructiveRMWord(target, scope) {
		t.Fatalf("an empty directory prefix must not hide the root target: %+v", target)
	}
}

func TestRapidTaintPivotTemporaryDirectoryBinding(t *testing.T) {
	checks := 0
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.SampledFrom([]string{"PWD", "OLDPWD"}).Draw(t, "directory binding")
		in, scope := inspectTestScope(`if choose; then unset ` + name + `; else ` + name + `=./outer; fi`)
		if in.budgetHit || len(scope.dirs.frames) != 2 {
			t.Fatalf("wanted both branches before temporary assignment, got %d (budget hit=%v)", len(scope.dirs.frames), in.budgetHit)
		}
		scope.saveTemporaryBindings()
		for i := range scope.dirs.frames {
			v := rapid.SampledFrom([]string{"./one", "./two", "./three"}).Draw(t, "temporary directory")
			scope.dirs.frames[i].updateBinding(name, shellWordVariant{text: v}, true)
		}
		scope.restoreTemporaryBindings([]string{name}, scope, false)
		want := map[shellWordVariant]bool{{dynamic: true}: true, {text: "./outer"}: true}
		for _, frame := range scope.dirs.frames {
			got, ok := frame.binding(name)
			if !ok || !want[got] {
				t.Fatalf("restored %s = %+v (present=%v), want an original branch binding", name, got, ok)
			}
			delete(want, got)
		}
		if len(want) != 0 {
			t.Fatalf("missing original bindings after rollback: %+v", want)
		}
		checks++
	})
	if checks == 0 {
		t.Fatal("rapid executed no directory rollback checks")
	}
}
