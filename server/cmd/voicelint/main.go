// Command voicelint runs deterministic outbound entity presentation scanning and golden corpus self-tests.
//
//persona:layer application
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

type cliScanResult struct {
	Lang         proto.VoiceLintLang          `json:"lang"`
	Observations []proto.VoiceLintObservation `json:"observations"`
	Count        int                          `json:"count"`
	Clean        bool                         `json:"clean"`
}

type cliSelfTestResult struct {
	Pass  bool   `json:"pass"`
	Cases int    `json:"cases"`
	Msg   string `json:"msg,omitempty"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("voicelint", flag.ContinueOnError)
	fs.SetOutput(stderr)

	selftest := fs.Bool("selftest", false, "run embedded golden entity-scanner selftest corpus")
	filePath := fs.String("file", "", "read input text from file path")
	useStdin := fs.Bool("stdin", false, "read input text from stdin (default when neither --file nor --selftest is set)")
	jsonOut := fs.Bool("json", false, "emit structured JSON output")
	audience := fs.String("audience", "", "target audience (im, doc, code_review, email)")
	autolinks := fs.String("autolinks", "", "comma-separated connector autolink prefixes (for example !,#)")
	handlePrefixes := fs.String("handle-prefixes", "", "comma-separated connector handle prefixes (for example ch_,usr_)")
	humanRefs := fs.String("human-refs", "", "comma-separated human-originated refs to exempt")
	failOnHits := fs.Bool("fail-on-hits", false, "exit 2 when observations > 0 (default exits 0)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "voicelint: unexpected positional arguments: %s\n", strings.Join(fs.Args(), " "))
		return 1
	}

	var fileSet, stdinSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "file":
			fileSet = true
		case "stdin":
			stdinSet = true
		}
	})

	if *selftest {
		if fileSet || stdinSet {
			fmt.Fprintln(stderr, "voicelint: --selftest cannot be combined with --file or --stdin")
			return 1
		}
		return runSelfTest(*jsonOut, stdout, stderr)
	}
	if fileSet && strings.TrimSpace(*filePath) == "" {
		fmt.Fprintln(stderr, "voicelint: --file path cannot be empty")
		return 1
	}
	if fileSet && *useStdin {
		fmt.Fprintln(stderr, "voicelint: --file and --stdin cannot be used together")
		return 1
	}

	var raw []byte
	var err error
	if *filePath != "" {
		raw, err = os.ReadFile(*filePath)
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: read %s: %v\n", *filePath, err)
			return 1
		}
	} else {
		raw, err = io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: read stdin: %v\n", err)
			return 1
		}
	}

	var opts []voicelint.EntityOption
	if a := strings.TrimSpace(*audience); a != "" {
		opts = append(opts, voicelint.WithEntityAudience(a))
	}
	if list := splitCSV(*autolinks); len(list) > 0 {
		opts = append(opts, voicelint.WithAutolinks(list))
	}
	if list := splitCSV(*handlePrefixes); len(list) > 0 {
		opts = append(opts, voicelint.WithHandlePrefixes(list))
	}
	if list := splitCSV(*humanRefs); len(list) > 0 {
		opts = append(opts, voicelint.WithHumanRefs(list))
	}

	text := string(raw)
	obs := voicelint.ScanEntityIDs(text, opts...)
	lang := voicelint.DetectLanguage(text)
	total := 0
	for _, o := range obs {
		total += o.Count
	}

	if *jsonOut {
		if obs == nil {
			obs = []proto.VoiceLintObservation{}
		}
		enc, err := json.Marshal(cliScanResult{
			Lang:         lang,
			Observations: obs,
			Count:        total,
			Clean:        total == 0,
		})
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: encode json: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(enc))
	} else if total == 0 {
		fmt.Fprintf(stdout, "CLEAN (0 observations, lang=%s)\n", lang)
	} else {
		fmt.Fprintf(stdout, "OBSERVATIONS (%d total, lang=%s)\n", total, lang)
		for _, o := range obs {
			fmt.Fprintf(stdout, "  %s: %d\n", o.Code, o.Count)
		}
	}

	if *failOnHits && total > 0 {
		return 2
	}
	return 0
}

func runSelfTest(jsonOut bool, stdout, stderr io.Writer) int {
	count := voicelint.SelfTestCount()
	err := voicelint.SelfTest()
	if jsonOut {
		res := cliSelfTestResult{Pass: err == nil, Cases: count}
		if err != nil {
			res.Msg = err.Error()
		}
		enc, mErr := json.Marshal(res)
		if mErr != nil {
			fmt.Fprintf(stderr, "voicelint: encode json: %v\n", mErr)
			return 1
		}
		fmt.Fprintln(stdout, string(enc))
		if err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "voicelint selftest: PASS (%d cases)\n", count)
	return 0
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
