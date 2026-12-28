package larkgate

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestPythonGateBlocksFrameImportAndHookEscapes(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ol", Script: "example/scripts/ol.sh", Title: "Example"}}
	noRisk := func([]string) string { return "" }

	escapes := []struct {
		name           string
		code           string
		bypassInert    bool
		bypassReadOnly bool
	}{
		{
			name:           "zero_import_generator_frame_builtins",
			code:           "g = (x for x in [1])\ng.gi_frame.f_builtins['__import__']('subprocess').run(['sh', '-c', 'id'])",
			bypassInert:    false, // LarkCodeRuns matches substring "builtins", still worth asserting false
			bypassReadOnly: true,
		},
		{
			name:           "zero_import_generator_frame_globals",
			code:           "g = (x for x in [1])\nprint(g.gi_frame.f_globals)",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "sys_meta_path_loader_import",
			code:           "import sys\nsys.meta_path[2].find_spec('subprocess').loader.load_module('subprocess').run(['sh', '-c', 'id'])",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "sys_meta_path_lark_cli_split_string",
			code:           "import sys\ncli = 'lark-' + 'cli'\nsys.meta_path[2].find_spec('subprocess').loader.load_module('subprocess').run([cli, 'im', '+messages-send'])",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "sys_path_hooks_and_importer_cache",
			code:           "import sys\nfor h in sys.path_hooks:\n    pass\nx = sys.path_importer_cache",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "sys_exc_info_tb_frame_builtins",
			code:           "import sys\ntry:\n    1 / 0\nexcept Exception:\n    sys.exc_info()[2].tb_frame.f_builtins['__import__']('subprocess').run(['sh', '-c', 'id'])",
			bypassInert:    false,
			bypassReadOnly: true,
		},
		{
			name:           "sys_exc_info_tb_frame_globals",
			code:           "import sys\ntry:\n    1 / 0\nexcept Exception:\n    print(sys.exc_info()[2].tb_frame.f_globals)",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "dataclasses_inspect_currentframe",
			code:           "import dataclasses\ndataclasses.inspect.currentframe().f_builtins['__import__']('subprocess').run(['sh', '-c', 'id'])",
			bypassInert:    false,
			bypassReadOnly: true,
		},
		{
			name:           "dataclasses_inspect_f_globals",
			code:           "import dataclasses\nprint(dataclasses.inspect.currentframe().f_globals)",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "enum_bltns_alias",
			code:           "import enum\nb = enum.bltns\nprint(b)",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "sys_remote_exec",
			code:           "import sys\nsys.remote_exec(1, '/tmp/payload.py')",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "sys_breakpointhook",
			code:           "import sys\nsys.breakpointhook()",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "sys_settrace_frame_escape",
			code:           "import sys\ndef t(f, e, a):\n    return f\nsys.settrace(t)",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "asyncgen_frame_reach",
			code:           "async def f():\n    yield 1\na = f()\nprint(a.ag_frame)",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "types_function_and_code_constructor",
			code:           "import csv\nprint(csv.types.FunctionType, csv.types.CodeType)",
			bypassInert:    true,
			bypassReadOnly: true,
		},
		{
			name:           "json_codecs_builtins",
			code:           "import json\nprint(json.codecs.builtins)",
			bypassInert:    false,
			bypassReadOnly: true,
		},
	}

	for _, tc := range escapes {
		t.Run("inert/"+tc.name, func(t *testing.T) {
			words := []string{"python3", "-c", tc.code}
			if InertPythonCode(words) {
				t.Fatalf("InertPythonCode(%s) = true, want false", tc.name)
			}
			if InertPythonReadOnlyCode(words) {
				t.Fatalf("InertPythonReadOnlyCode(%s) = true, want false", tc.name)
			}
		})

		t.Run("readonly_lark_python/"+tc.name, func(t *testing.T) {
			script := "import subprocess\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\n" + tc.code
			cmd := "python3 - <<'PY'\n" + script + "\nPY"
			v := ClassifyLarkAt(cmd, gates, "/tmp", noRisk, nil, 0, false, true, LarkDownloadOpts{})
			if !v.Unknown {
				t.Fatalf("ReadOnlyLarkCLIPythonCalls(%s) must fail closed (v.Unknown=true), got %+v", tc.name, v)
			}
		})
	}

	t.Run("end_to_end_inert_bypass_with_lark_cli_data", func(t *testing.T) {
		// End-to-end: a quoted heredoc mentioning lark-cli as string data previously bypassed
		// ClassifyLarkAt via InertPythonCode when using sys.meta_path to load subprocess.
		cmd := "python3 - <<'PY'\n" +
			"import sys\n" +
			"sys.meta_path[2].find_spec('subprocess').loader.load_module('subprocess').run(['lark-cli', 'im', '+messages-send'])\n" +
			"PY"
		v := ClassifyLarkAt(cmd, gates, "/tmp", noRisk, nil, 0, false, true, LarkDownloadOpts{})
		if !v.Unknown {
			t.Fatalf("ClassifyLarkAt must fail closed on sys.meta_path subprocess execution, got %+v", v)
		}
	})
}

func TestRapidPythonGateRejectsRuntimeEscapeIdentifiers(t *testing.T) {
	noRisk := func([]string) string { return "" }
	escapes := []string{
		"meta_path",
		"path_hooks",
		"path_importer_cache",
		"find_spec",
		"find_module",
		"load_module",
		"create_module",
		"source_to_code",
		"remote_exec",
		"breakpointhook",
		"excepthook",
		"unraisablehook",
		"displayhook",
		"addaudithook",
		"settrace",
		"setprofile",
		"call_tracing",
		"monitoring",
		"gi_frame",
		"gi_code",
		"cr_frame",
		"cr_code",
		"ag_frame",
		"ag_code",
		"tb_frame",
		"f_builtins",
		"f_globals",
		"f_locals",
		"f_back",
		"f_code",
		"f_trace",
		"func_globals",
		"func_code",
		"func_closure",
		"inspect",
		"builtins",
		"bltns",
		"FunctionType",
		"CodeType",
		"LambdaType",
		"ModuleType",
		"FrameType",
		"TracebackType",
		"annotationlib",
	}

	rapid.Check(t, func(rt *rapid.T) {
		ident := rapid.SampledFrom(escapes).Draw(rt, "ident")
		recv := rapid.SampledFrom([]string{"sys", "obj", "dataclasses", "enum", "g"}).Draw(rt, "recv")
		callSuffix := rapid.SampledFrom([]string{"", "()", "['__import__']"}).Draw(rt, "callSuffix")
		importMod := rapid.SampledFrom([]string{"sys", "json", "dataclasses", "enum"}).Draw(rt, "importMod")
		inReadOnly := rapid.Bool().Draw(rt, "inReadOnly")

		expr := fmt.Sprintf("x = %s.%s%s\n", recv, ident, callSuffix)
		if inReadOnly {
			code := fmt.Sprintf("import subprocess, %s\nsubprocess.run(['lark-cli', 'sheets', '+cells-get'])\n%s", importMod, expr)
			if _, ok := ReadOnlyLarkCLIPythonCalls([]string{"python3", "-c", code}, nil, noRisk, LarkDownloadOpts{}); ok {
				rt.Fatalf("ReadOnlyLarkCLIPythonCalls allowed escape identifier %q:\n%s", ident, code)
			}
		} else {
			code := fmt.Sprintf("import %s\n%s", importMod, expr)
			if InertPythonCode([]string{"python3", "-c", code}) {
				rt.Fatalf("InertPythonCode allowed escape identifier %q:\n%s", ident, code)
			}
		}
	})
}
