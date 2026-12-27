// Command model-vitals is the Persona Model Vitals extension (docs/extensions/model-vitals.md):
// it compares local model speed (TTFT, measured vs estimated TPS), reasoning behavior (explicit
// reasoning tokens vs visible thinking proxy), and tool usage (multi-tool rate and measurable
// overlap) across Codex, Claude Code, and Antigravity runtimes.
//
// The Hub starts `model-vitals` with no arguments and pulls derived numeric aggregates over
// Persona Link from `model-vitals node` running on user-selected Linux/macOS computers.
// No raw prompts, message text, or file paths leave a computer.
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/nwverse/persona/sdk/go/ext"
)

const usage = `model-vitals: Compare local model speed, reasoning, and tool behavior across runtimes.

  model-vitals           run the Hub extension process (started by personad on stdio)
  model-vitals node      run the read-only computer collector over Persona Link
  model-vitals manifest  print the runtime manifest JSON
`

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-h", "--help", "help":
			fmt.Print(usage)
		case "manifest":
			_, _ = os.Stdout.Write(manifest)
		case "node":
			ext.Main(nodeProgram())
		default:
			log.Fatalf("model-vitals: unknown command %q\n\n%s", os.Args[1], usage)
		}
		return
	}
	ext.Main(hubProgram(newApp("")))
}
