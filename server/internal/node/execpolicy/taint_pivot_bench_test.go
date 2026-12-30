package execpolicy

import "testing"

func BenchmarkInspectTaintPivotDirectoryBranches(b *testing.B) {
	for _, tc := range []struct{ name, script string }{
		{"straight", `cd ./out && printf '%s' "$PWD"`},
		{"branch_expansion", `cd ./one; cd ./two; cd ./three; printf '%s' "$PWD"`},
		{"repeated_inline", `cd ./one; cd ./two; cd ./three; sh -c ':' "$PWD"; sh -c ':' "$PWD"; sh -c ':' "$PWD"`},
		{"branch_assignments", `if choose; then PWD=/workspace/one; else PWD=/workspace/two; fi; SAVED=$PWD; cd ./one; printf '%s' "$SAVED:$PWD"`},
		{"env_operands", `env DOC-TITLE=sample LABEL=sample printf '%s' example`},
		{"temporary_pwd", `PWD=/tmp eval :; printf '%s' "$PWD"`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				InspectTaintPivotBash("/workspace/project", tc.script)
			}
		})
	}
}
