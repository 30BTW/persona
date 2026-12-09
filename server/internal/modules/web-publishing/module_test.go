package webpublishing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	webpublishing "github.com/nwverse/persona/server/internal/modules/web-publishing"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stubWebPublishPort struct {
	available  bool
	lastCaller modapi.WebPublishCaller
	lastReq    modapi.WebPublishRequest
	res        modapi.WebPublishResult
	err        error
}

func (s *stubWebPublishPort) Available(context.Context) bool { return s.available }
func (s *stubWebPublishPort) CanDraft(context.Context, modapi.WebPublishCaller) bool {
	return s.available
}
func (s *stubWebPublishPort) Execute(_ context.Context, caller modapi.WebPublishCaller, req modapi.WebPublishRequest) (modapi.WebPublishResult, error) {
	s.lastCaller = caller
	s.lastReq = req
	return s.res, s.err
}
func (s *stubWebPublishPort) OnDraftSettled(assistantwire.ArtifactDraftSettledEvent) {}
func (s *stubWebPublishPort) OnStateSettled(assistantwire.ArtifactStateSettledEvent) {}
func (s *stubWebPublishPort) OnHubEvent(string, []byte) bool                         { return false }

type stubReviewSharesPort struct {
	listReq     assistantwire.ReviewsListParams
	commentsReq modapi.ReviewCommentsGetRequest
	out         string
	err         error
}

func (s *stubReviewSharesPort) ListShares(_ context.Context, req assistantwire.ReviewsListParams) (string, error) {
	s.listReq = req
	return s.out, s.err
}

func (s *stubReviewSharesPort) GetComments(_ context.Context, req modapi.ReviewCommentsGetRequest) (string, error) {
	s.commentsReq = req
	return s.out, s.err
}

type fakeHost struct {
	port    modapi.WebPublishPort
	reviews modapi.ReviewSharesPort
	tools   map[string]modapi.MCPTool
}

func (h *fakeHost) Logf(string, ...any)                                        {}
func (h *fakeHost) AddSetting(modapi.Setting) error                            { return nil }
func (h *fakeHost) AddScheduleFacts(modapi.ScheduleFacts) error                { return nil }
func (h *fakeHost) AddHubRoute(string, http.HandlerFunc) error                 { return nil }
func (h *fakeHost) AddBackgroundJob(string, func(context.Context) error) error { return nil }
func (h *fakeHost) AddMCPTool(t modapi.MCPTool) error {
	if h.tools == nil {
		h.tools = map[string]modapi.MCPTool{}
	}
	h.tools[t.Name] = t
	return nil
}
func (h *fakeHost) Tasks() modapi.TaskPort                     { return nil }
func (h *fakeHost) Todos() modapi.TodoPort                     { return nil }
func (h *fakeHost) Inbox() modapi.InboxPort                    { return nil }
func (h *fakeHost) Later() modapi.LaterPort                    { return nil }
func (h *fakeHost) Schedule() modapi.SchedulePort              { return nil }
func (h *fakeHost) Feed() modapi.FeedPort                      { return nil }
func (h *fakeHost) Delivery() modapi.DeliveryPort              { return nil }
func (h *fakeHost) DayRecap() modapi.DayRecapPort              { return nil }
func (h *fakeHost) Prompts() modapi.PromptPort                 { return nil }
func (h *fakeHost) WeeklyReview() modapi.WeeklyReviewPort      { return nil }
func (h *fakeHost) OwnerUtterances() modapi.OwnerUtterancePort { return nil }
func (h *fakeHost) SecondOpinion() modapi.SecondOpinionPort    { return nil }
func (h *fakeHost) WebPublish() modapi.WebPublishPort          { return h.port }
func (h *fakeHost) ReviewShares() modapi.ReviewSharesPort      { return h.reviews }

func TestModuleManifestRegistrationAndStrictToolDecode(t *testing.T) {
	info := (webpublishing.Module{}).Info()
	if info.ID != "web-publishing" || info.Feature != "module.web-publishing" {
		t.Fatalf("unexpected manifest info: %+v", info)
	}
	wantTools := []string{modapi.WebPublishToolName, modapi.ReviewSharesListToolName, modapi.ReviewCommentsGetToolName}
	if !slices.Equal(info.MCPTools, wantTools) {
		t.Fatalf("unexpected mcp_tools: %+v", info.MCPTools)
	}

	port := &stubWebPublishPort{
		available: true,
		res: modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomePublished,
			ArtifactID: "art_1",
			Version:    1,
			URL:        "https://pages.example.com/s/tok1/",
		},
	}
	reviews := &stubReviewSharesPort{out: "<untrusted_external_data/>"}
	host := &fakeHost{port: port, reviews: reviews}
	if err := (webpublishing.Module{}).Register(host); err != nil {
		t.Fatalf("Register: %v", err)
	}
	tool, ok := host.tools[modapi.WebPublishToolName]
	if !ok {
		t.Fatal("web_publish tool not registered")
	}
	if tool.Available == nil || !tool.Available(context.Background()) {
		t.Fatal("expected tool.Available == true when port available")
	}

	// Strict unknown field rejection.
	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: wireids.MachineID("m1"),
		Session: wireids.SessionID("c1"),
		Args:    modapi.ToolArgs(`{"html":"<p>hi</p>","auto_approve":true}`),
	}); err == nil {
		t.Fatal("expected unknown field auto_approve to be rejected")
	}

	// Valid publish call dispatches to port.
	res, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: wireids.MachineID("m1"),
		Session: wireids.SessionID("c1"),
		Args:    modapi.ToolArgs(`{"title":"Demo","html":"<p>hi</p>","network_level":"offline"}`),
	})
	if err != nil {
		t.Fatalf("tool.Run: %v", err)
	}
	if port.lastCaller.MachineID != "m1" || port.lastCaller.SessionID != "c1" {
		t.Fatalf("caller = %+v", port.lastCaller)
	}
	if port.lastReq.Title != "Demo" || port.lastReq.NetworkLevel != modapi.WebPublishNetworkOffline {
		t.Fatalf("req = %+v", port.lastReq)
	}
	var decoded modapi.WebPublishResult
	if err := json.Unmarshal([]byte(res.Text), &decoded); err != nil {
		t.Fatalf("unmarshal tool output: %v (raw=%s)", err, res.Text)
	}
	if decoded.Status != modapi.WebPublishOutcomePublished || !strings.Contains(decoded.URL, "pages.example.com") {
		t.Fatalf("unexpected tool output: %+v", decoded)
	}

	// Available returns false when port unavailable.
	port.available = false
	if tool.Available(context.Background()) {
		t.Fatal("expected tool.Available == false when port unavailable")
	}

	// Review tools strict decode and default include_comments=true.
	listTool := host.tools[modapi.ReviewSharesListToolName]
	if _, err := listTool.Run(context.Background(), modapi.ToolCall{Args: modapi.ToolArgs(`{"unknown":true}`)}); err == nil {
		t.Fatal("expected unknown field in review_shares_list to be rejected")
	}
	if _, err := listTool.Run(context.Background(), modapi.ToolCall{Args: modapi.ToolArgs(`{"source_machine":"m1","include_revoked":true}`)}); err != nil {
		t.Fatalf("review_shares_list Run: %v", err)
	}
	if reviews.listReq.SourceMachine != "m1" || !reviews.listReq.IncludeRevoked {
		t.Fatalf("unexpected listReq: %+v", reviews.listReq)
	}

	commentsTool := host.tools[modapi.ReviewCommentsGetToolName]
	if _, err := commentsTool.Run(context.Background(), modapi.ToolCall{Args: modapi.ToolArgs(`{"id":"rev_1","section_key":"sec-1"}`)}); err != nil {
		t.Fatalf("review_comments_get Run: %v", err)
	}
	if reviews.commentsReq.ID != "rev_1" || reviews.commentsReq.SectionKey != "sec-1" || !reviews.commentsReq.IncludeComments {
		t.Fatalf("unexpected commentsReq: %+v", reviews.commentsReq)
	}
	if _, err := commentsTool.Run(context.Background(), modapi.ToolCall{Args: modapi.ToolArgs(`{"id":"rev_1","include_comments":false}`)}); err != nil {
		t.Fatalf("review_comments_get include_comments=false Run: %v", err)
	}
	if reviews.commentsReq.IncludeComments {
		t.Fatal("expected IncludeComments=false")
	}
}

func TestWebPublishToolDescriptionSchemaAndStateDecode(t *testing.T) {
	port := &stubWebPublishPort{
		available: true,
		res: modapi.WebPublishResult{
			Status:     modapi.WebPublishOutcomeStateRead,
			DataTrust:  assistantwire.ArtifactStateDataTrust,
			ArtifactID: "art_1",
			Scope:      assistantwire.ArtifactStateScopeMine,
		},
	}
	host := &fakeHost{port: port, reviews: &stubReviewSharesPort{}}
	if err := (webpublishing.Module{}).Register(host); err != nil {
		t.Fatalf("Register: %v", err)
	}
	tool := host.tools[modapi.WebPublishToolName]

	// 1. Description covers design 10.1 guidance while staying compact.
	if len(tool.Description) > 2000 {
		t.Fatalf("web_publish description grew too large (%d bytes)", len(tool.Description))
	}
	for _, want := range []string{
		"window.persona.storage",
		"ready",
		"mode",
		"signIn()",
		"get(",
		"set(",
		"delete(",
		"list(",
		"'mine'",
		"'public-read'",
		"localStorage",
		"IndexedDB",
		"persona-login-badge",
		"URL params",
		"Service Workers",
		"relative",
		"state_list",
		"state_get",
		"state_set",
		"state_delete",
		"'guest-append'",
		"append('guest-append',",
		"canAppend",
		"guest_append",
		"VALUE_TOO_LARGE",
		"RATE_LIMITED",
		"retryAfter",
		"QUOTA_EXCEEDED",
		"GUEST_APPEND_DISABLED",
	} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("web_publish description missing %q", want)
		}
	}

	// 2. Schema stays portable: valid JSON, non-empty enums without "", required fields defined, and every property typed.
	var schema map[string]any
	if err := json.Unmarshal([]byte(tool.InputSchema), &schema); err != nil {
		t.Fatalf("unmarshal input schema: %v", err)
	}
	props, _ := schema["properties"].(map[string]any)
	for name, rawProp := range props {
		p, _ := rawProp.(map[string]any)
		if _, ok := p["type"]; !ok {
			t.Errorf("web_publish schema property %q missing type", name)
		}
		if rawEnum, hasEnum := p["enum"]; hasEnum {
			vals, ok := rawEnum.([]any)
			if !ok || len(vals) == 0 {
				t.Errorf("web_publish schema property %q has empty enum", name)
			}
			for _, v := range vals {
				if s, ok := v.(string); ok && s == "" {
					t.Errorf("web_publish schema property %q enum contains empty string", name)
				}
			}
		}
	}

	// 3. State action decoding (including explicit null value and if_match=0).
	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: "m1",
		Session: "s1",
		Args:    modapi.ToolArgs(`{"action":"state_list","target_artifact_id":"art_1","scope":"mine","prefix":"items/","limit":25,"cursor":"items/a","include_values":true}`),
	}); err != nil {
		t.Fatalf("state_list Run: %v", err)
	}
	if port.lastReq.Action != modapi.WebPublishActionStateList ||
		port.lastReq.TargetArtifactID != "art_1" ||
		port.lastReq.Scope != assistantwire.ArtifactStateScopeMine ||
		port.lastReq.Prefix != "items/" ||
		port.lastReq.Limit != 25 ||
		port.lastReq.Cursor != "items/a" ||
		!port.lastReq.IncludeValues {
		t.Fatalf("unexpected state_list req: %+v", port.lastReq)
	}

	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: "m1",
		Session: "s1",
		Args:    modapi.ToolArgs(`{"action":"state_set","target_artifact_id":"art_1","scope":"public-read","key":"flag","value":null,"if_match":0}`),
	}); err != nil {
		t.Fatalf("state_set null Run: %v", err)
	}
	if port.lastReq.Action != modapi.WebPublishActionStateSet ||
		port.lastReq.Scope != assistantwire.ArtifactStateScopePublicRead ||
		port.lastReq.Key != "flag" ||
		string(port.lastReq.Value) != "null" ||
		port.lastReq.IfMatch == nil || *port.lastReq.IfMatch != 0 {
		t.Fatalf("unexpected state_set req: %+v (val=%q)", port.lastReq, string(port.lastReq.Value))
	}

	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: "m1",
		Session: "s1",
		Args:    modapi.ToolArgs(`{"action":"state_delete","target_artifact_id":"art_1","scope":"mine","key":"k1","if_match":3}`),
	}); err != nil {
		t.Fatalf("state_delete Run: %v", err)
	}
	if port.lastReq.Action != modapi.WebPublishActionStateDelete ||
		port.lastReq.IfMatch == nil || *port.lastReq.IfMatch != 3 {
		t.Fatalf("unexpected state_delete req: %+v", port.lastReq)
	}

	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: "m1",
		Session: "s1",
		Args:    modapi.ToolArgs(`{"action":"state_get","target_artifact_id":"art_1","scope":"mine","key":"k1","confirm_auto":true}`),
	}); err == nil {
		t.Fatal("expected unknown field confirm_auto to be rejected")
	}

	// 4. The guest-append switch and scope (#27556).
	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: "m1",
		Session: "s1",
		Args:    modapi.ToolArgs(`{"action":"guest_append","target_artifact_id":"art_1","enabled":false}`),
	}); err != nil {
		t.Fatalf("guest_append Run: %v", err)
	}
	if port.lastReq.Action != modapi.WebPublishActionGuestAppend || port.lastReq.GuestAppend != modapi.WebPublishSwitchOff {
		t.Fatalf("unexpected guest_append req: %+v", port.lastReq)
	}
	for args, want := range map[string]modapi.WebPublishSwitch{
		`{"action":"guest_append","target_artifact_id":"art_1","enabled":true}`: modapi.WebPublishSwitchOn,
		`{"action":"guest_append","target_artifact_id":"art_1"}`:                modapi.WebPublishSwitchUnset,
	} {
		if _, err := tool.Run(context.Background(), modapi.ToolCall{Machine: "m1", Session: "s1", Args: modapi.ToolArgs(args)}); err != nil || port.lastReq.GuestAppend != want {
			t.Fatalf("%s = %q %v", args, port.lastReq.GuestAppend, err)
		}
	}
	if _, err := tool.Run(context.Background(), modapi.ToolCall{
		Machine: "m1",
		Session: "s1",
		Args:    modapi.ToolArgs(`{"action":"state_list","target_artifact_id":"art_1","scope":"guest-append","prefix":"c/"}`),
	}); err != nil || port.lastReq.Scope != assistantwire.ArtifactStateScopeGuestAppend {
		t.Fatalf("state_list guest-append Run: %v (%+v)", err, port.lastReq)
	}
}
