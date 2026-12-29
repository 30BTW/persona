package larkgateport

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func testReadPipelineGates() []proto.CommandGate {
	return []proto.CommandGate{{
		Command: "example-api",
		Script:  "example/scripts/api.sh",
		Title:   "Example",
		Rules: []proto.LarkRule{
			{Method: "GET", Path: "**", Action: "allow"},
			{Method: "HEAD", Path: "**", Action: "allow"},
		},
	}}
}

func validTestTimeout(s string) bool {
	return s == "30" || s == "10s"
}

func TestReadFormattingPipelineFilterArgumentBoundaries(t *testing.T) {
	gates := testReadPipelineGates()

	unsafe := []struct {
		name string
		cmd  string
	}{
		{"jq env leak", `example-api GET /accounts | jq -n env`},
		{"jq $ENV leak", `example-api GET /accounts | jq -n '$ENV'`},
		{"jq rawfile read", `example-api GET /accounts | jq --rawfile s /etc/passwd -n '$s'`},
		{"jq slurpfile read", `example-api GET /accounts | jq --slurpfile s /etc/passwd -n '$s'`},
		{"jq from-file", `example-api GET /accounts | jq -f /tmp/filter.jq`},
		{"jq file operand", `example-api GET /accounts | jq . /etc/passwd`},
		{"head file operand", `example-api GET /accounts | head -n 100 /etc/passwd`},
		{"head bare file", `example-api GET /accounts | head /etc/passwd`},
		{"tail file operand", `example-api GET /accounts | tail -n +1 /etc/passwd`},
		{"tail follow", `example-api GET /accounts | tail -f`},
		{"tail follow long", `example-api GET /accounts | tail --follow`},
		{"grep file operand", `example-api GET /accounts | grep root /etc/passwd`},
		{"grep recursive", `example-api GET /accounts | grep -r secret`},
		{"grep pattern file", `example-api GET /accounts | grep -f /etc/passwd`},
		{"grep long pattern file", `example-api GET /accounts | grep --file=/etc/passwd`},
		{"cut file operand", `example-api GET /accounts | cut -d: -f1 /etc/passwd`},
		{"cut end-of-options file", `example-api GET /accounts | cut -f 1 -- /etc/passwd`},
		{"cut unknown flag", `example-api GET /accounts | cut --unknown -f1`},
		{"wc file operand", `example-api GET /accounts | wc -c /etc/passwd`},
		{"wc files0-from", `example-api GET /accounts | wc --files0-from=/etc/passwd`},
		{"wc files0-from abbrev", `example-api GET /accounts | wc --fi=/etc/passwd`},
		{"column file operand", `example-api GET /accounts | column -t /etc/passwd`},
		{"column bare file", `example-api GET /accounts | column /etc/passwd`},
		{"tr unknown flag", `example-api GET /accounts | tr --unknown a b`},
		{"tr too many operands", `example-api GET /accounts | tr a b c`},
		{"tr missing set1", `example-api GET /accounts | tr`},
		{"tr translate missing set2", `example-api GET /accounts | tr a`},
		{"tr delete with two sets", `example-api GET /accounts | tr -d a b`},
		{"tr delete long with two sets", `example-api GET /accounts | tr --delete a b`},
		{"tr squeeze delete missing set2", `example-api GET /accounts | tr -ds a`},
		{"tr squeeze delete long missing set2", `example-api GET /accounts | tr --delete --squeeze-repeats a`},
		{"tr squeeze delete too many operands", `example-api GET /accounts | tr -ds a b c`},
		{"tr squeeze too many operands", `example-api GET /accounts | tr -s a b c`},
		{"tr flag after operand", `example-api GET /accounts | tr a -d`},
		{"tr long flag value syntax", `example-api GET /accounts | tr --delete=1 a`},
	}

	for _, tc := range unsafe {
		t.Run("unsafe/"+tc.name, func(t *testing.T) {
			if ReadFormattingPipeline(tc.cmd, gates, validTestTimeout) {
				t.Errorf("ReadFormattingPipeline(%q) = true, want false", tc.cmd)
			}
		})
	}

	benign := []struct {
		name string
		cmd  string
	}{
		{"jq field", `example-api GET /accounts | jq -r '.accounts[] | .status'`},
		{"head count", `example-api GET /accounts | head -5`},
		{"head plus count", `example-api GET /accounts | head -n +2`},
		{"tail count", `example-api GET /accounts | tail -30`},
		{"tail reverse", `example-api GET /accounts | tail -r`},
		{"grep pattern", `example-api GET /accounts | grep -i active`},
		{"cut fields", `example-api GET /accounts | cut -d: -f 1,2`},
		{"tr translate", `example-api GET /accounts | tr a b`},
		{"tr delete", `example-api GET /accounts | tr -d '\r'`},
		{"tr delete long", `example-api GET /accounts | tr --delete '\r'`},
		{"tr squeeze single set", `example-api GET /accounts | tr -s ' '`},
		{"tr squeeze two sets", `example-api GET /accounts | tr -s a b`},
		{"tr squeeze delete", `example-api GET /accounts | tr -ds a b`},
		{"tr squeeze delete long", `example-api GET /accounts | tr --delete --squeeze-repeats a b`},
		{"tr end-of-options dash operands", `example-api GET /accounts | tr -- -a -b`},
		{"tr delete end-of-options dash operand", `example-api GET /accounts | tr -d -- -a`},
		{"wc lines", `example-api GET /accounts | wc -l`},
		{"column table", `example-api GET /accounts | column -t -s ,`},
		{"chained pipeline", `timeout 30 example-api GET /accounts 2>&1 | jq . 2>&1 | tail -30`},
	}

	for _, tc := range benign {
		t.Run("benign/"+tc.name, func(t *testing.T) {
			if !ReadFormattingPipeline(tc.cmd, gates, validTestTimeout) {
				t.Errorf("ReadFormattingPipeline(%q) = false, want true", tc.cmd)
			}
		})
	}
}

func TestReadFormattingPipelineRejectsSampledFileOperands(t *testing.T) {
	gates := testReadPipelineGates()
	rapid.Check(t, func(t *rapid.T) {
		path := rapid.SampledFrom([]string{
			"/etc/passwd",
			"/tmp/out.txt",
			"~/.ssh/id_rsa",
			".env",
			"notes.txt",
		}).Draw(t, "path")
		filter := rapid.SampledFrom([]string{"jq", "head", "tail", "grep", "cut", "wc", "column"}).Draw(t, "filter")
		var stage string
		switch filter {
		case "jq":
			mode := rapid.IntRange(0, 2).Draw(t, "jq_mode")
			switch mode {
			case 0:
				stage = fmt.Sprintf("jq . %s", path)
			case 1:
				stage = fmt.Sprintf("jq --rawfile s %s -n '$s'", path)
			default:
				stage = fmt.Sprintf("jq -f %s", path)
			}
		case "head":
			n := rapid.IntRange(1, 100).Draw(t, "n")
			stage = fmt.Sprintf("head -n %d %s", n, path)
		case "tail":
			n := rapid.IntRange(1, 100).Draw(t, "n")
			stage = fmt.Sprintf("tail -n +%d %s", n, path)
		case "grep":
			if rapid.Bool().Draw(t, "from_file") {
				stage = fmt.Sprintf("grep -f %s", path)
			} else {
				stage = fmt.Sprintf("grep root %s", path)
			}
		case "cut":
			f := rapid.IntRange(1, 5).Draw(t, "field")
			stage = fmt.Sprintf("cut -f %d %s", f, path)
		case "wc":
			if rapid.Bool().Draw(t, "files0") {
				stage = fmt.Sprintf("wc --files0-from=%s", path)
			} else {
				stage = fmt.Sprintf("wc -c %s", path)
			}
		case "column":
			stage = fmt.Sprintf("column -t %s", path)
		}
		cmd := "example-api GET /accounts | " + stage
		if ReadFormattingPipeline(cmd, gates, validTestTimeout) {
			t.Fatalf("ReadFormattingPipeline(%q) = true, want false", cmd)
		}
	})
}

func TestIsSafeTrFilterArgsProperty(t *testing.T) {
	gates := testReadPipelineGates()
	validShortChars := []byte{'c', 'C', 't', 'd', 's'}
	validLongFlags := []string{"--complement", "--truncate-set1", "--delete", "--squeeze-repeats"}
	invalidFlags := []string{"-z", "-dz", "-sz", "--unknown", "--help", "--version", "--delete=1", "--squeeze-repeats=true"}
	plainOperands := []string{"a", "b", "a-z", "A-Z", "0-9", "-", "_", ",", ":"}
	dashOperands := []string{"-a", "-d", "-s", "--delete", "--"}

	rapid.Check(t, func(rt *rapid.T) {
		var args []string
		hasDelete := false
		hasSqueeze := false
		hasInvalid := false

		// Generate 0..4 flags before operands (short clusters and long flags).
		nFlags := rapid.IntRange(0, 4).Draw(rt, "n_flags")
		for i := 0; i < nFlags; i++ {
			if rapid.Bool().Draw(rt, fmt.Sprintf("long_flag_%d", i)) {
				fl := rapid.SampledFrom(validLongFlags).Draw(rt, fmt.Sprintf("long_%d", i))
				args = append(args, fl)
				if fl == "--delete" {
					hasDelete = true
				}
				if fl == "--squeeze-repeats" {
					hasSqueeze = true
				}
			} else {
				clusterLen := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("short_len_%d", i))
				buf := make([]byte, 1+clusterLen)
				buf[0] = '-'
				for j := 0; j < clusterLen; j++ {
					ch := rapid.SampledFrom(validShortChars).Draw(rt, fmt.Sprintf("short_ch_%d_%d", i, j))
					buf[1+j] = ch
					if ch == 'd' {
						hasDelete = true
					}
					if ch == 's' {
						hasSqueeze = true
					}
				}
				args = append(args, string(buf))
			}
		}

		// Optionally inject an unrecognized flag before `--`.
		if rapid.Bool().Draw(rt, "inject_invalid_flag") {
			bad := rapid.SampledFrom(invalidFlags).Draw(rt, "invalid_flag")
			args = append(args, bad)
			hasInvalid = true
		}

		useEndOfOpts := rapid.Bool().Draw(rt, "end_of_opts")
		if useEndOfOpts {
			args = append(args, "--")
		}

		// Generate 0..4 operands covering the 0-3+ boundary matrix.
		nOperands := rapid.IntRange(0, 4).Draw(rt, "n_operands")
		for i := 0; i < nOperands; i++ {
			var op string
			if useEndOfOpts && rapid.Bool().Draw(rt, fmt.Sprintf("dash_op_%d", i)) {
				op = rapid.SampledFrom(dashOperands).Draw(rt, fmt.Sprintf("dash_operand_%d", i))
			} else {
				op = rapid.SampledFrom(plainOperands).Draw(rt, fmt.Sprintf("plain_operand_%d", i))
			}
			args = append(args, op)
		}

		// Optionally append a flag after at least one operand (without `--`): must always fail closed.
		if !useEndOfOpts && nOperands > 0 && rapid.Bool().Draw(rt, "flag_after_operand") {
			trailing := rapid.SampledFrom([]string{"-d", "-s", "-c", "--delete", "--squeeze-repeats"}).Draw(rt, "trailing_flag")
			args = append(args, trailing)
			hasInvalid = true
		}

		var want bool
		if hasInvalid {
			want = false
		} else {
			switch {
			case hasDelete && !hasSqueeze:
				want = nOperands == 1
			case !hasDelete && hasSqueeze:
				want = nOperands == 1 || nOperands == 2
			default:
				want = nOperands == 2
			}
		}

		if got := isSafeTrFilterArgs(args); got != want {
			rt.Fatalf("isSafeTrFilterArgs(%q) = %v, want %v (del=%v squeeze=%v operands=%d invalid=%v)",
				args, got, want, hasDelete, hasSqueeze, nOperands, hasInvalid)
		}

		cmd := "example-api GET /accounts | tr"
		if len(args) > 0 {
			cmd += " " + strings.Join(args, " ")
		}
		if got := ReadFormattingPipeline(cmd, gates, validTestTimeout); got != want {
			rt.Fatalf("ReadFormattingPipeline(%q) = %v, want %v", cmd, got, want)
		}
	})
}
