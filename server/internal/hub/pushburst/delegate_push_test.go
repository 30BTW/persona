package pushburst_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func alertOfPayload(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	return payload["aps"].(map[string]any)["alert"].(map[string]any)
}

// A question the assistant left to the user says what it recommends in the push.
func TestDelegatedQuestionPushSaysTheRecommendation(t *testing.T) {
	ix := proto.Interaction{ID: "ix_1", Kind: proto.IxQuestion, SessionTitle: "修登录", // i18n-ignore: exact zh-Hans fixture title
		Questions: []proto.Question{{Question: "用哪个分支？"}}} // i18n-ignore: exact zh-Hans fixture question
	if body := alertOfPayload(t, pushburst.InteractionPayloadIn(i18n.ZhHans, ix, "m1"))["body"]; body != "用哪个分支？" { // i18n-ignore: exact zh-Hans expected body
		t.Fatalf("plain body %q", body)
	}
	ix.Delegate = &proto.Delegate{What: "修登录", Recommend: "main"} // i18n-ignore: exact zh-Hans fixture
	body, _ := alertOfPayload(t, pushburst.InteractionPayloadIn(i18n.ZhHans, ix, "m1"))["body"].(string)
	if !strings.HasPrefix(body, "用哪个分支？\n") || !strings.Contains(body, "main") { // i18n-ignore: exact zh-Hans expected prefix
		t.Fatalf("body %q", body)
	}
}
