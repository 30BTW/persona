package models

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelConfigSaveRefusalUsesConfigWording(t *testing.T) {
	req := func(s *Component, method, id, body, lang string) (int, string) {
		res, err := serveHTTP(context.Background(), s.host.(*serviceHost), assistantwire.HTTPRequest{
			Method: method,
			Path:   "/api/v1/model-config/purposes/" + id,
			Body:   []byte(body),
			Header: map[string][]string{"Accept-Language": {lang}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res.Status, string(res.Body)
	}

	t.Run("plain refusal in en and zh-Hans", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{
			{Name: "claude"},
			{Name: "agy", Source: "zshrc", Agent: "agy", DisplayName: "Antigravity CLI"},
		}
		cur := purposeOf(t, s, "assistant")
		body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.agy"}`, cur.Revision)
		for _, tc := range []struct {
			lang, want, forbid string
		}{
			{"en", "Choose another one.", "wasn’t sent"},
			{"zh-Hans", "请换一个。", "没有发出"},
		} {
			code, got := req(s, http.MethodPatch, "assistant", body, tc.lang)
			if code != http.StatusBadRequest {
				t.Fatalf("%s: status = %d %s", tc.lang, code, got)
			}
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.forbid) {
				t.Fatalf("%s: unexpected refusal %q (want %q, forbid %q)", tc.lang, got, tc.want, tc.forbid)
			}
		}
	})

	t.Run("instead variant names assistant companion", func(t *testing.T) {
		s, f, _ := modelService(t)
		f.launcherList = []proto.Launcher{
			{Name: "claude"},
			{Name: "grok", Source: "paseo", Agent: "grok", DisplayName: "Grok"},
			{Name: "grok-chat", Source: "grok-chat", Agent: "grok", DisplayName: "Grok Assistant", Assistant: true, AssistantFor: "grok"},
		}
		cur := purposeOf(t, s, "assistant")
		body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.grok"}`, cur.Revision)
		code, got := req(s, http.MethodPatch, "assistant", body, "zh-Hans")
		if code != http.StatusBadRequest {
			t.Fatalf("status = %d %s", code, got)
		}
		if !strings.Contains(got, "Grok Assistant") || !strings.Contains(got, "助手对话请选") || strings.Contains(got, "没有发出") {
			t.Fatalf("unexpected instead refusal: %q", got)
		}
	})
}
