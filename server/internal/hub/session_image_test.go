package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionImagePreviewHTTP(t *testing.T) {
	original := proto.Image{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString([]byte("original"))}
	version := original.ContentVersion()
	m := wireNodeRPC(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
			ItemID    string `json:"item_id"`
			Preview   int    `json:"preview"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || method != "session.image" || p.SessionID != "chat" || p.ItemID != "item#1" {
			t.Errorf("unexpected image request %s %s (%v)", method, raw, err)
		}
		switch p.Preview {
		case 0, 128: // no preview requested, or an older peer ignored the preview spec
			return original, nil
		case 320, 800:
			return proto.Image{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString([]byte("preview")), Preview: p.Preview, Version: version}, nil
		default:
			t.Errorf("unexpected preview size %d", p.Preview)
			return nil, nil
		}
	})
	h := &Hub{}
	const path = "/api/v1/sessions/m1/chat/items/item%231/image"
	get := func(query, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path+query, nil)
		r.SetPathValue("sid", "chat")
		r.SetPathValue("iid", "item#1")
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		h.sessionImage(w, r, m)
		return w
	}

	full := get("", "")
	if full.Code != http.StatusOK || full.Body.String() != "original" || full.Header().Get("ETag") == "" {
		t.Fatalf("original status=%d headers=%v body=%q", full.Code, full.Header(), full.Body)
	}
	q := "?preview=800&v=" + version
	w := get(q, full.Header().Get("ETag"))
	tag := w.Header().Get("ETag")
	if w.Code != http.StatusOK || w.Body.String() != "preview" || !strings.Contains(tag, "800-"+version) ||
		w.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Fatalf("versioned preview status=%d headers=%v body=%q", w.Code, w.Header(), w.Body)
	}
	if cached := get(q, "W/"+tag); cached.Code != http.StatusNotModified || cached.Body.Len() != 0 || cached.Header().Get("ETag") != tag {
		t.Fatalf("cached preview status=%d headers=%v body=%q", cached.Code, cached.Header(), cached.Body)
	}
	if changed := get("?preview=320", tag); changed.Code != http.StatusOK || changed.Header().Get("ETag") == tag || changed.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("different size status=%d headers=%v", changed.Code, changed.Header())
	}
	if stale := get("?preview=800&v=stale", ""); stale.Code != http.StatusOK || stale.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("stale version status=%d headers=%v", stale.Code, stale.Header())
	}
	if bad := get("?preview=5000", ""); bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid preview status=%d", bad.Code)
	}
	older := get("?preview=128&v=stale&token=test-token", "")
	location, err := url.Parse(older.Header().Get("Location"))
	if older.Code != http.StatusFound || older.Header().Get("Cache-Control") != "private, no-store" ||
		err != nil || location.RequestURI() != path+"?token=test-token" {
		t.Fatalf("legacy redirect status=%d headers=%v", older.Code, older.Header())
	}
}
