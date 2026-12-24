package closeout

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var applicabilityAttrs = lazyre.New(`\b(merged|deployed)\s*=\s*"([^"]*)"`)

// ExplicitlyNA distinguishes an explicit n/a merged/deployed pair from absent, repeated, or
// unrecognized delivery facts in a reply's own final Closeout record.
func ExplicitlyNA(block string) bool {
	if report, ok := textfmt.FinalWorkReport(block); ok {
		return report.Merged == "n/a" && report.Deployed == "n/a"
	}
	end := strings.IndexByte(block, '>')
	if end < 0 {
		return false
	}
	mergedNA, deployedNA := false, false
	attrs := applicabilityAttrs.FindAllStringSubmatch(block[:end], -1)
	if len(attrs) != 2 {
		return false
	}
	for _, a := range attrs {
		if a[1] == "merged" {
			mergedNA = strings.EqualFold(a[2], "n/a")
		} else {
			deployedNA = strings.EqualFold(a[2], "n/a")
		}
	}
	return mergedNA && deployedNA
}
