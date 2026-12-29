package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func seedKBRecentBench(b *testing.B) (*Component, time.Time) {
	b.Helper()
	f := newFakeHub()
	f.SetStore(newKBStore())
	f.hello.KB = &assistantwire.KBSettings{}
	f.logf = func(string, ...any) {}
	c := New(f, Options{Dir: b.TempDir()})
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{} }
	reg := seam.NewRegistry(f, f, f, f)
	reg.Register(NewModule(c))
	reg.Seal()
	b.Cleanup(c.End)

	e, err := c.Get(context.Background())
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	oldAt := now.Add(-72 * time.Hour)
	since := now.Add(-24 * time.Hour)

	writeMeta := func(kind, id string, v any) {
		p := e.Store.Path(kind, id, "meta.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			b.Fatal(err)
		}
		raw, err := json.Marshal(v)
		if err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			b.Fatal(err)
		}
	}

	const perKind = 40
	for i := range perKind {
		ts := oldAt.Add(-time.Duration(i) * time.Minute)
		if i == 0 {
			ts = now.Add(-time.Duration(i+1) * time.Minute)
		}
		writeMeta(kb.KindProject, fmt.Sprintf("proj-%02d", i), &kb.Project{
			Slug: fmt.Sprintf("proj-%02d", i), Name: fmt.Sprintf("Project %02d", i), Status: "active", Updated: ts,
		})
		writeMeta(kb.KindTopic, fmt.Sprintf("topic-%02d", i), &kb.Topic{
			Slug: fmt.Sprintf("topic-%02d", i), Name: fmt.Sprintf("Topic %02d", i), Updated: ts,
		})
		writeMeta(kb.KindChat, fmt.Sprintf("chat-%02d", i), &kb.Chat{
			ID: fmt.Sprintf("chat-%02d", i), Source: "lark", SourceID: fmt.Sprintf("c%02d", i),
			Kind: "group", Name: fmt.Sprintf("Chat %02d", i), Created: oldAt, LastAt: ts,
		})
		writeMeta(kb.KindPerson, fmt.Sprintf("person-%02d", i), &kb.Person{
			ID: fmt.Sprintf("person-%02d", i), Source: "lark", SourceID: fmt.Sprintf("u%02d", i),
			Name: fmt.Sprintf("Person %02d", i), LastSeen: ts,
		})
		for _, itemKind := range []string{kb.KindDoc, kb.KindMeeting, kb.KindEvent} {
			writeMeta(itemKind, fmt.Sprintf("%s-%02d", itemKind, i), &kb.Item{
				Kind: itemKind, ID: fmt.Sprintf("%s-%02d", itemKind, i),
				Title: fmt.Sprintf("%s Title %02d", itemKind, i), At: ts, Seen: ts,
			})
		}
	}
	return c, since
}

func BenchmarkKBRecent_LegacySevenKindList(b *testing.B) {
	c, since := seedKBRecentBench(b)
	type listEntry struct {
		Kind    string    `json:"kind"`
		ID      string    `json:"id"`
		Name    string    `json:"name"`
		Updated time.Time `json:"updated"`
	}
	type listResp struct {
		Items []listEntry `json:"items"`
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		var matched []listEntry
		for _, kind := range defaultKBRecentKinds {
			rec := httptest.NewRecorder()
			serveHTTP(c, rec, httptest.NewRequest(http.MethodGet, "/api/v1/kb/"+kind, nil))
			if rec.Code != http.StatusOK {
				b.Fatalf("GET /api/v1/kb/%s = %d", kind, rec.Code)
			}
			var out listResp
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				b.Fatal(err)
			}
			for _, e := range out.Items {
				if !e.Updated.Before(since) {
					matched = append(matched, e)
				}
			}
		}
		slices.SortFunc(matched, func(a, b listEntry) int {
			return b.Updated.Compare(a.Updated)
		})
		if len(matched) < 3 {
			b.Fatalf("matched = %d, want >= 3", len(matched))
		}
	}
}

func BenchmarkKBRecent_Endpoint(b *testing.B) {
	c, since := seedKBRecentBench(b)
	url := "/api/v1/kb/recent?since=" + since.Format(time.RFC3339) + "&limit=3&kinds=" + strings.Join(defaultKBRecentKinds, ",")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rec := httptest.NewRecorder()
		serveHTTP(c, rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("GET %s = %d", url, rec.Code)
		}
		var out assistantwire.KBRecentResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			b.Fatal(err)
		}
		if out.Count < 3 || len(out.Items) != 3 {
			b.Fatalf("unexpected recent response: count=%d len=%d", out.Count, len(out.Items))
		}
	}
}
