package execpolicy

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
	"pgregory.net/rapid"
)

const scopeTestCwd = "/workspace/project"

func inspectTestScope(src string) (*taintShellInspector, *shellVarScope) {
	in := &taintShellInspector{baseCwd: scopeTestCwd, home: "/home/example"}
	scope := newShellVarScope(in.baseCwd, in.home)
	in.inspectScript(src, scope, 0)
	return in, scope
}

func scopeWord(t *testing.T, scope *shellVarScope, text string) shellWord {
	t.Helper()
	tree, err := shellcmd.ParseAST(": " + text)
	if err != nil {
		t.Fatal(err)
	}
	word, _ := scope.decodeShellWord(tree.Stmts[0].Cmd.(*syntax.CallExpr).Args[1])
	return word
}

func checkScopeValues(t *testing.T, scope *shellVarScope, word string, want ...string) {
	t.Helper()
	var got []string
	for _, v := range scopeWord(t, scope, word).allVariants() {
		if v.dynamic || v.unknownDir {
			t.Fatalf("%s has an unresolved variant: %+v", word, v)
		}
		if !slices.Contains(got, v.text) {
			got = append(got, v.text)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %q, want %q", word, got, want)
	}
}

func TestTaintPivotScopeState(t *testing.T) {
	for _, tc := range []struct {
		name, script, word string
		want               []string
	}{
		{"pwd override", `if choose; then PWD=/workspace/one; fi`, `"$PWD"`, []string{"/workspace/one", scopeTestCwd}},
		{"alias keeps frame pair", `cd ./one; SAVED=$PWD; cd ./two`, `"$SAVED:$PWD"`, []string{scopeTestCwd + ":" + scopeTestCwd, scopeTestCwd + ":" + scopeTestCwd + "/two", scopeTestCwd + "/one:" + scopeTestCwd + "/one", scopeTestCwd + "/one:" + scopeTestCwd + "/one/two"}},
		{"alias common value", `cd .; SAVED=$PWD`, `"$SAVED"`, []string{scopeTestCwd}},
		{"case forced body", `case x in x) ITEM=first ;& y) OUTPUT=$ITEM ;; *) OUTPUT=other ;; esac`, `"$OUTPUT"`, []string{"first"}},
		{"case resume consumes path", `case x in x) ITEM=resume ;;& y) ITEM=skipped ;; x) OUTPUT=$ITEM ;; *) OUTPUT=other ;; esac`, `"$OUTPUT"`, []string{"resume"}},
		{"case ordinary branches isolated", `ITEM=outer; case x in y) ITEM=wrong ;; x) OUTPUT=$ITEM ;; *) OUTPUT=other ;; esac`, `"$OUTPUT"`, []string{"outer"}},
		{"case distinct entries", `ITEM=initial; case "$CHOICE" in a) ITEM=fall ;& b) OUTPUT=$ITEM ;; *) OUTPUT=default ;; esac`, `"$OUTPUT"`, []string{"fall", "initial", "default"}},
		{"eval restores prefix", `ITEM=outer; ITEM=inner eval 'ITEM=temporary'`, `"$ITEM"`, []string{"outer"}},
		{"eval restores absent prefix", `ITEM=inner eval ':'`, `"$ITEM"`, nil},
		{"eval nested prefix", `ITEM=outer; ITEM=inner eval "LABEL=nested eval 'OUTPUT=updated'; SAVED=\$ITEM"`, `"$ITEM:$SAVED:$OUTPUT"`, []string{"outer:inner:updated"}},
		{"eval restores pwd override", `PWD=/workspace/outer; PWD=/workspace/inner eval 'cd ./one'`, `"$PWD"`, []string{"/workspace/outer"}},
		{"eval restores oldpwd override", `OLDPWD=./outer; OLDPWD=./inner eval 'cd ./one'`, `"$OLDPWD"`, []string{"./outer"}},
		{"eval keeps dependencies aligned", `if choose; then ITEM=one; SOURCE='RESULT=$ITEM'; else ITEM=two; SOURCE='RESULT=$ITEM'; fi; eval "$SOURCE"`, `"$RESULT:$ITEM"`, []string{"one:one", "two:two"}},
		{"eval repeats in a new scope", `ITEM=one; eval 'FIRST=$ITEM'; ITEM=two; eval 'FIRST=$ITEM'`, `"$FIRST"`, []string{"two"}},
		{"eval keeps ordinary change", `ITEM=inner eval 'OUTPUT=$ITEM'`, `"$OUTPUT"`, []string{"inner"}},
		{"eval keeps cwd", `ITEM=inner eval 'cd ./one || cd ./two'`, `"$PWD"`, []string{scopeTestCwd, scopeTestCwd + "/one", scopeTestCwd + "/two"}},
		{"eval keeps stack", `ITEM=inner eval 'pushd -n ./one'; popd`, `"$PWD"`, []string{scopeTestCwd, scopeTestCwd + "/one"}},
		{"oldpwd raw text", `OLDPWD=./one/../; OLDPWD+=two`, `"$OLDPWD"`, []string{"./one/../two"}},
		{"oldpwd relative cd", `OLDPWD=./one/../; OLDPWD+=two; cd -`, `"$PWD"`, []string{scopeTestCwd, scopeTestCwd + "/two"}},
		{"prefix pwd cd", `PWD=/tmp cd /`, `"$PWD"`, []string{"/", scopeTestCwd}},
		{"prefix pwd pushd", `PWD=/tmp pushd /`, `"$PWD"`, []string{"/", scopeTestCwd}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, scope := inspectTestScope(tc.script)
			if in.budgetHit {
				t.Fatal("analysis stopped early")
			}
			if tc.want == nil {
				for _, v := range scopeWord(t, scope, tc.word).allVariants() {
					if !v.dynamic || v.unknownDir {
						t.Fatalf("temporary binding was not removed: %+v", v)
					}
				}
				return
			}
			checkScopeValues(t, scope, tc.word, tc.want...)
		})
	}
}

func TestTaintPivotTemporaryOLDPWDLeavesNoDynamicBinding(t *testing.T) {
	_, scope := inspectTestScope(`OLDPWD=/tmp cd /tmp`)
	sawMoved := false
	for _, f := range scope.dirs.frames {
		if v, ok := f.binding("OLDPWD"); ok {
			t.Fatalf("temporary OLDPWD left an explicit binding: %+v", v)
		}
		if f.cwd.path == "/tmp" {
			sawMoved = true
			v, ok := f.value("OLDPWD")
			if !ok || v.text != scopeTestCwd || v.dynamic || v.unknownDir {
				t.Fatalf("OLDPWD after cd = %+v (known=%v), want %q", v, ok, scopeTestCwd)
			}
		}
	}
	if !sawMoved {
		t.Fatal("cd /tmp did not produce a moved frame")
	}
}

func TestTaintPivotRepeatedInlineScriptBudget(t *testing.T) {
	in, scope := inspectTestScope(`cd ./one; cd ./two; ` + strings.Repeat(`sh -c ':' "$PWD"; `, maxTaintShellParses/2) + `CHECK=finished`)
	if in.budgetHit || in.parses != 2 {
		t.Fatalf("expected only the outer and inner scripts to be parsed, got %d, exhausted=%v", in.parses, in.budgetHit)
	}
	checkScopeValues(t, scope, `"$CHECK"`, "finished")
}

func TestTaintPivotOldPWDLimit(t *testing.T) {
	for _, script := range []string{
		`OLDPWD=/` + strings.Repeat("x", maxTaintVarBytes),
		`OLDPWD=/` + strings.Repeat("x", maxTaintVarBytes-1) + `; OLDPWD+=x`,
	} {
		_, scope := inspectTestScope(script + `; cd -`)
		for _, frame := range scope.dirs.frames {
			if len(frame.cwd.path) > maxTaintVarBytes || len(frame.oldCwd.path) > maxTaintVarBytes {
				t.Fatal("directory state retained an oversized value")
			}
		}
		if !slices.ContainsFunc(scope.dirs.frames, func(f shellDirFrame) bool { return f.cwd.unknown }) {
			t.Fatal("oversized directory must be unknown")
		}
	}
}

func TestTaintPivotArithmeticAssignmentLabel(t *testing.T) {
	for _, tc := range []struct {
		expr string
		want bool
	}{{"counter=1", false}, {"counter+=1", true}, {"counter=counter+1", true}} {
		t.Run(tc.expr, func(t *testing.T) {
			in := &taintShellInspector{}
			scope := newShellVarScope(scopeTestCwd, "")
			scope.credVars["counter"] = true
			tree, err := shellcmd.ParseAST("for (( " + tc.expr + "; 0; 0 )); do :; done")
			if err != nil {
				t.Fatal(err)
			}
			in.inspectStmts(tree.Stmts, scope, 0)
			if scope.credVars["counter"] != tc.want {
				t.Fatalf("counter label = %v, want %v", scope.credVars["counter"], tc.want)
			}
		})
	}
}

func TestTaintPivotAttachedChdir(t *testing.T) {
	for _, options := range [][3]string{{"env", "-C", "-C"}, {"env", "--chdir", "--chdir="}, {"sudo", "-D", "-D"}, {"sudo", "--chdir", "--chdir="}} {
		t.Run(options[0]+options[1], func(t *testing.T) {
			for _, spelling := range []string{options[1] + ` "$PWD/out"`, options[2] + `"$PWD/out"`} {
				in, scope := inspectTestScope(`cd ./one`)
				words := []shellWord{{text: options[0]}}
				for _, arg := range strings.Fields(spelling) {
					words = append(words, scopeWord(t, scope, arg))
				}
				words = append(words, shellWord{text: ":"})
				in.stripCommandWrappers(words, scope)
				checkScopeValues(t, scope, `"$PWD"`, scopeTestCwd+"/out", scopeTestCwd+"/one/out")
			}
		})
	}
}

func TestRapidTaintPivotScopeAliases(t *testing.T) {
	tree, err := shellcmd.ParseAST(`: "$SAVED:$PWD"`)
	if err != nil {
		t.Fatal(err)
	}
	word := tree.Stmts[0].Cmd.(*syntax.CallExpr).Args[1]
	checks := 0
	rapid.Check(t, func(t *rapid.T) {
		checks++
		first := rapid.SampledFrom([]string{"one", "two", "three"}).Draw(t, "first")
		second := rapid.SampledFrom([]string{"four", "five", "six"}).Draw(t, "second")
		in, scope := inspectTestScope(`cd ./` + first + `; SAVED=$PWD; cd ./` + second)
		if in.budgetHit {
			t.Fatal("analysis stopped early")
		}
		expanded, _ := scope.decodeShellWord(word)
		want := map[string]bool{}
		for _, base := range []string{scopeTestCwd, scopeTestCwd + "/" + first} {
			want[base+":"+base] = true
			want[base+":"+base+"/"+second] = true
		}
		for _, v := range expanded.allVariants() {
			if v.dynamic || v.unknownDir || !want[v.text] {
				t.Fatalf("unexpected alias pair %+v", v)
			}
			delete(want, v.text)
		}
		if len(want) != 0 {
			t.Fatalf("missing alias pairs: %v", want)
		}
	})
	if checks == 0 {
		t.Fatal("rapid executed no cases")
	}
}
