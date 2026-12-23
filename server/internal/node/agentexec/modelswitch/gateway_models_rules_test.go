package modelswitch_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func modelIDs(models []proto.AgentModel) []string {
	var out []string
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

// The gateway's models go after the CLI's list, without those it has already (by id or as an alias resolves, with or
// without [1m]), so a list the CLI made from its cache of this gateway is not doubled.
func TestWithGatewayModelsAddsWhatIsMissing(t *testing.T) {
	cli := []proto.AgentModel{
		{ID: "default", Default: true},
		{ID: "opus", Resolved: "claude-opus-5-5[1m]"},
		{ID: "claude-opus-4-8", Description: "From gateway"},
	}
	gw := []proto.AgentModel{{ID: "claude-opus-5-5"}, {ID: "claude-opus-4-8"}, {ID: "anthropic-compat/glm-5.3"}, {ID: "anthropic-compat/glm-5.3"}}
	if got, want := modelIDs(modelswitch.WithGatewayModels(cli, gw)), []string{"default", "opus", "claude-opus-4-8", "anthropic-compat/glm-5.3"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := modelswitch.WithGatewayModels(cli, nil); len(got) != len(cli) {
		t.Fatalf("nothing from the gateway: %v", modelIDs(got))
	}
}

// Anthropic's own API is not a gateway: Claude Code asks it for no list, and neither does the node.
func TestGatewayModelsSkipsAnthropicsOwnAPI(t *testing.T) {
	for base, want := range map[string]bool{"https://api.anthropic.com": true, "https://API.Anthropic.com/v1": true,
		"https://gw.example.com": false, "https://anthropic.example.com": false} {
		if got := modelswitch.FirstPartyHost(base); got != want {
			t.Errorf("%s: %v", base, got)
		}
	}
}

func TestGatewayChatModelIDNamespacesAndFiltering(t *testing.T) {
	for _, id := range []string{
		"vendor/chat-model-20261128-loadtest",
		"provider/model-v2-20261128-preview",
		"org/next-pro",
		"vendor/model-x",
		"realtime/chat-model-20261128",
		"flux-gw/next-pro",
		"video-lab/model-v2",
		"audio-route/chat-pro",
	} {
		if !modelswitch.GatewayChatModelID(id) {
			t.Errorf("GatewayChatModelID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{
		"",
		"   ",
		"-flag",
		"bad model id",
		"$(id)",
		"text-embedding-3-large",
		"openai/text-embedding-3-large",
		"tts-1",
		"openai/tts-1",
		"whisper-1",
		"openai/whisper-1",
		"dall-e-3",
		"openai/dall-e-3",
		"gpt-image-1",
		"openai/gpt-image-1",
		"omni-moderation-latest",
		"vendor/bge-reranker-v2-m3",
		"embedding/v1",
		"tts/hd",
	} {
		if modelswitch.GatewayChatModelID(id) {
			t.Errorf("GatewayChatModelID(%q) = true, want false", id)
		}
	}
}

func TestGatewayModelsBaseURLNormalization(t *testing.T) {
	for in, want := range map[string]string{
		"https://gw.example.com":                     "https://gw.example.com",
		"https://gw.example.com/":                    "https://gw.example.com",
		"https://gw.example.com/v1":                  "https://gw.example.com",
		"https://gw.example.com/v1/":                 "https://gw.example.com",
		"https://gw.example.com/v1/messages":         "https://gw.example.com",
		"https://gw.example.com/prefix/v1":           "https://gw.example.com/prefix",
		"https://gw.example.com/prefix/v1/messages/": "https://gw.example.com/prefix",
		"https://user:pass@gw.example.com/v1":        "",
		"https://user@gw.example.com":                "",
		"https://gw.example.com/v1?foo=bar":          "",
		"https://gw.example.com/v1?":                 "",
		"https://gw.example.com/v1#frag":             "",
		"https://gw.example.com#":                    "",
		"ftp://gw.example.com":                       "",
		"javascript:alert(1)":                        "",
		"https://":                                   "",
		"/v1":                                        "",
		"mailto:user@example.com":                    "",
		"":                                           "",
	} {
		if got := modelswitch.GatewayModelsBaseURL(in); got != want {
			t.Errorf("GatewayModelsBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseGatewayModelsPage(t *testing.T) {
	models, next, ok := modelswitch.ParseGatewayModelsPage([]byte(`{
		"data": [
			{"id": "vendor/chat-model-20261128-loadtest", "display_name": "Vendor Loadtest"},
			{"id": "openai/text-embedding-3-large"},
			{"id": "org/next-pro", "name": "Next Pro", "description": "New chat model"}
		],
		"has_more": true,
		"last_id": "org/next-pro"
	}`))
	if !ok || next != "org/next-pro" {
		t.Fatalf("ParseGatewayModelsPage(data) ok=%v next=%q", ok, next)
	}
	if got, want := modelIDs(models), []string{"vendor/chat-model-20261128-loadtest", "org/next-pro"}; !slices.Equal(got, want) {
		t.Fatalf("models = %v, want %v", got, want)
	}
	if models[0].Name != "Vendor Loadtest" || models[0].Description != "From gateway" || models[1].Name != "Next Pro" || models[1].Description != "New chat model" {
		t.Fatalf("metadata mismatch: %+v", models)
	}

	alt, nextAlt, okAlt := modelswitch.ParseGatewayModelsPage([]byte(`{"models":[{"id":"provider/model-v2-20261128-preview"}]}`))
	if !okAlt || nextAlt != "" || !slices.Equal(modelIDs(alt), []string{"provider/model-v2-20261128-preview"}) {
		t.Fatalf("ParseGatewayModelsPage(models) = %v %q %v", modelIDs(alt), nextAlt, okAlt)
	}

	if _, _, okBad := modelswitch.ParseGatewayModelsPage([]byte(`{}`)); okBad {
		t.Fatal("object without data or models should return ok=false")
	}
	for _, raw := range []string{
		`{"data":[{"id":"org/next-pro"}],"has_more":true}`,
		`{"data":[{"id":"org/next-pro"}],"has_more":true,"last_id":"   "}`,
		`{"data":[],"has_more":true,"last_id":""}`,
	} {
		if _, _, okMissing := modelswitch.ParseGatewayModelsPage([]byte(raw)); okMissing {
			t.Fatalf("ParseGatewayModelsPage(%s) ok=true, want false when has_more has no cursor", raw)
		}
	}
}

func TestFetchGatewayModelsPaginatesAndNormalizesBaseURL(t *testing.T) {
	var paths []string
	var failPage2 bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("x-api-key") != "sk-test" {
			http.Error(w, "missing key", http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("after_id") {
		case "":
			io.WriteString(w, `{"data":[{"id":"org/next-pro","display_name":"Next Pro"},{"id":"openai/text-embedding-3-large"}],"has_more":true,"last_id":"org/next-pro"}`)
		case "org/next-pro":
			if failPage2 {
				http.Error(w, "upstream error", http.StatusBadGateway)
				return
			}
			io.WriteString(w, `{"data":[{"id":"vendor/chat-model-20261128-loadtest"},{"id":"provider/model-v2-20261128-preview"}],"has_more":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL+"/v1", "", "sk-test", "", nil)
	want := []string{"org/next-pro", "vendor/chat-model-20261128-loadtest", "provider/model-v2-20261128-preview"}
	if !slices.Equal(modelIDs(got), want) {
		t.Fatalf("models = %v, want %v (requests=%v)", modelIDs(got), want, paths)
	}

	failPage2 = true
	if partial := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL+"/v1", "", "sk-test", "", nil); partial != nil {
		t.Fatalf("partial paginated error should return nil, got %v", modelIDs(partial))
	}
}

func TestFetchGatewayModelsRejectsUnsafeBaseURLAndPreservesPrefix(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/tenant/v1/models" || r.URL.Query().Get("limit") != "1000" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("after_id") {
		case "":
			io.WriteString(w, `{"data":[{"id":"org/next-pro"}],"has_more":true,"last_id":"cur?a=1&b=2#x"}`)
		case "cur?a=1&b=2#x":
			io.WriteString(w, `{"data":[{"id":"vendor/model-x"}],"has_more":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	host := strings.TrimPrefix(srv.URL, "http://")
	for _, bad := range []string{
		"http://user:pass@" + host + "/tenant/v1",
		srv.URL + "/tenant/v1?extra=1",
		srv.URL + "/tenant/v1#section",
	} {
		if got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), bad, "", "sk-test", "", nil); got != nil {
			t.Fatalf("FetchGatewayModels(%q) = %v, want nil", bad, modelIDs(got))
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("unsafe base URLs triggered %d outbound requests, want 0", calls.Load())
	}

	got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL+"/tenant/v1/messages", "", "sk-test", "", nil)
	want := []string{"org/next-pro", "vendor/model-x"}
	if !slices.Equal(modelIDs(got), want) {
		t.Fatalf("prefixed fetch = %v, want %v", modelIDs(got), want)
	}
}

func TestFetchGatewayModelsPaginationSafety(t *testing.T) {
	t.Run("missing cursor with has_more fails closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"data":[{"id":"org/next-pro"}],"has_more":true,"last_id":""}`)
		}))
		defer srv.Close()
		if got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL, "", "sk-test", "", nil); got != nil {
			t.Fatalf("missing cursor returned %v, want nil", modelIDs(got))
		}
	})

	t.Run("repeated cursor fails closed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("after_id") {
			case "":
				io.WriteString(w, `{"data":[{"id":"org/model-1"}],"has_more":true,"last_id":"cursor-1"}`)
			case "cursor-1":
				io.WriteString(w, `{"data":[{"id":"org/model-2"}],"has_more":true,"last_id":"cursor-1"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		if got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL, "", "sk-test", "", nil); got != nil {
			t.Fatalf("repeated cursor returned %v, want nil", modelIDs(got))
		}
	})

	t.Run("page cap exhaustion fails closed while 16th terminal page succeeds", func(t *testing.T) {
		var stopAtSixteen atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			page := 1
			if after := r.URL.Query().Get("after_id"); after != "" {
				fmt.Sscanf(after, "cursor-%d", &page)
				page++
			}
			hasMore := true
			lastID := fmt.Sprintf("cursor-%d", page)
			if stopAtSixteen.Load() && page == 16 {
				hasMore = false
				lastID = ""
			}
			fmt.Fprintf(w, `{"data":[{"id":"org/model-%02d"}],"has_more":%t,"last_id":%q}`, page, hasMore, lastID)
		}))
		defer srv.Close()

		if got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL, "", "sk-test", "", nil); got != nil {
			t.Fatalf("16-page exhaustion with has_more=true returned %d models, want nil", len(got))
		}

		stopAtSixteen.Store(true)
		got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL, "", "sk-test", "", nil)
		if len(got) != 16 {
			t.Fatalf("16-page terminal response returned %d models, want 16", len(got))
		}
	})
}

func TestFetchGatewayModelsBudgetBoundary(t *testing.T) {
	const budget = 16 << 20
	makePaddedPage := func(prefix, suffix string, totalLen int) []byte {
		pad := totalLen - len(prefix) - len(suffix)
		if pad < 0 {
			t.Fatalf("totalLen %d smaller than payload %d", totalLen, len(prefix)+len(suffix))
		}
		buf := make([]byte, 0, totalLen)
		buf = append(buf, prefix...)
		buf = append(buf, bytes.Repeat([]byte(" "), pad)...)
		buf = append(buf, suffix...)
		return buf
	}

	const half = budget / 2
	page1 := makePaddedPage(`{"data":[{"id":"org/model-1"}],"has_more":true,"last_id":"p1"`, `}`, half)
	page2Exact := makePaddedPage(`{"data":[{"id":"org/model-2"}],"has_more":false`, `}`, budget-len(page1))
	page2Over := makePaddedPage(`{"data":[{"id":"org/model-2"}],"has_more":false`, `}`, budget-len(page1)+1)

	var exceed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("after_id") {
		case "":
			w.Write(page1)
		case "p1":
			if exceed.Load() {
				w.Write(page2Over)
			} else {
				w.Write(page2Exact)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	got := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL, "", "sk-test", "", nil)
	if want := []string{"org/model-1", "org/model-2"}; !slices.Equal(modelIDs(got), want) {
		t.Fatalf("exact 16 MiB cumulative response = %v, want %v", modelIDs(got), want)
	}

	exceed.Store(true)
	if over := modelswitch.FetchGatewayModels(context.Background(), srv.Client(), srv.URL, "", "sk-test", "", nil); over != nil {
		t.Fatalf("16 MiB + 1 byte cumulative response returned %v, want nil", modelIDs(over))
	}
}
