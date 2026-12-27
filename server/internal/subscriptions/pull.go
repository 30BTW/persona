package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/jsonsubset"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/subscriptions/shaping"
)

// Run window: every run re-reads this much before the newest item it had; the first looks back a day.
const (
	overlap   = 60 * time.Minute
	firstBack = 24 * time.Hour
	callLimit = 60 * time.Second
)

// admit finds source and tool in the connector's current catalog and holds the tool to the read-only rule
// (docs/extensions/subscriptions.md "Read-only tools"): only a tool the catalog declares read-only (ReadCatalog has
// already refused a catalog whose hints contradict that), and never one whose name says it writes. Hints only refuse.
func admit(sources []connector.CatalogSource, source, tool string) (connector.CatalogSource, connector.CatalogTool, *Problem) {
	for _, s := range sources {
		if s.ID != source {
			continue
		}
		for _, t := range s.Tools {
			if t.Name != tool {
				continue
			}
			if p := refusal(t); p != nil {
				return s, t, p
			}
			return s, t, nil
		}
		return s, connector.CatalogTool{}, &Problem{Code: CodeNotReadOnly, Message: fmt.Sprintf("The source has no read-only tool %q.", tool)}
	}
	return connector.CatalogSource{}, connector.CatalogTool{}, &Problem{Code: CodeNotReadOnly, Message: "The connector does not offer this source."}
}

// refusal is why a catalog tool cannot be subscribed to, nil when it can.
func refusal(t connector.CatalogTool) *Problem {
	if a := t.Annotations; !t.ReadOnly || a != nil && (a.ReadOnlyHint != nil && !*a.ReadOnlyHint || a.DestructiveHint != nil && *a.DestructiveHint) {
		return &Problem{Code: CodeAnnotation, Message: "The tool is marked as one that changes something."}
	}
	if v := connector.WriteVerb(t.Name); v != "" {
		return &Problem{Code: CodeWriteVerb, Message: fmt.Sprintf("The tool's name says it changes something (%s).", v)}
	}
	return nil
}

// pulled is what one call of a recipe gave: the page as the recipe reads it, or why there is none (Problem).
type pulled struct {
	shaping.Page
	limit     int           // the page size the call asked for (0: not said)
	retry     time.Duration // rate_limited: how long the connector asked to wait
	connError bool          // the connector itself could not be reached
}

// pull calls the recipe's tool once for one page of the original window and reads what it answers. current is the
// durable position committed by the preceding page, nil for a new window. A non-nil continuation in the result is
// committed only with this page's items; nil means this was the terminal page.
func pull(ctx context.Context, c connector.Connector, source string, r Recipe, since, until time.Time, loc *time.Location,
	label string, current *Continuation, inputSchema json.RawMessage) pulled {
	call, problem := shaping.Prepare(r, since, loc, current, inputSchema)
	if problem != nil {
		return pulled{Page: shaping.Page{Problem: problem}}
	}
	p := pulled{limit: call.PageLimit()}
	cctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	out, err := connector.CallCatalog(cctx, c, connector.CatalogQuery{Source: source, Tool: r.Tool, Args: call.Args()})
	if err != nil {
		p.Problem, p.retry, p.connError = callProblem(err)
		return p
	}
	p.Page = call.Read(out, until, label)
	return p
}

// callProblem reads a failed call: rate_limited with its wait, a connector that cannot be reached now, a refusal, or
// any other failure (whose words are not kept: they may quote the source).
func callProblem(err error) (*Problem, time.Duration, bool) {
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case wire.ConnectorErrorCodeRateLimited:
			var d struct {
				RetryAfter float64 `json:"retry_after"`
			}
			_ = json.Unmarshal(re.Data, &d)
			const maxRetryAfter = 24 * time.Hour
			var wait time.Duration
			switch {
			case math.IsNaN(d.RetryAfter) || d.RetryAfter <= 0:
				wait = time.Minute
			case math.IsInf(d.RetryAfter, 1) || d.RetryAfter >= float64(maxRetryAfter/time.Second):
				wait = maxRetryAfter
			default:
				wait = time.Duration(d.RetryAfter * float64(time.Second))
				if wait <= 0 {
					wait = time.Minute
				}
			}
			return &Problem{Code: CodeRateLimited, Message: "The connector asked to wait before the next call."}, wait, false
		case wire.ConnectorErrorCodeNotReadOnly:
			return &Problem{Code: CodeNotReadOnly, Message: "The connector refused the tool as not read-only."}, 0, false
		case wire.ConnectorErrorCodeNotSignedIn, wire.ConnectorErrorCodeOffline, wire.ConnectorErrorCodeNoMachine:
			return &Problem{Code: CodeNotConnected, Message: "The connector cannot be reached now."}, 0, true
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Problem{Code: CodeCallFailed, Message: "The connector did not answer in time."}, 0, false
	}
	return &Problem{Code: CodeCallFailed, Message: "The connector's call failed."}, 0, false
}

// fingerprint is a tool as a recipe depends on it: its name, its input schema and its read-only declarations.
func fingerprint(t connector.CatalogTool) string {
	schema := []byte(t.InputSchema)
	if v, err := jsonsubset.Decode(schema); err == nil {
		schema, _ = json.Marshal(v) // map keys sorted: the same schema written another way is the same tool
	}
	ann, _ := json.Marshal(t.Annotations)
	return hashOf(t.Name, string(schema), strconv.FormatBool(t.ReadOnly), string(ann))[:32]
}

// statusOf maps a problem to the HTTP status the API answers it with.
func statusOf(code string) int {
	switch code {
	case CodeNotConnected, CodeRateLimited:
		return http.StatusServiceUnavailable
	case CodeBadRecipe, CodeBadRequest:
		return http.StatusBadRequest
	}
	return http.StatusUnprocessableEntity
}
