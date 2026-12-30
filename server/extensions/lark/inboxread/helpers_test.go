package inboxread

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

type langKey struct{}

// in makes what the collector writes for people come out in lang, Chinese without it.
func in(ctx context.Context, lang string) context.Context {
	return context.WithValue(ctx, langKey{}, lang)
}

func testLang(ctx context.Context) string {
	if lang, ok := ctx.Value(langKey{}).(string); ok {
		return lang
	}
	return "zh-Hans"
}

func langCollector(reader Reader, now func() time.Time) *Collector {
	c := New(reader, now)
	c.Serve(testLang, nil)
	return c
}

func testCollector(t *testing.T, scenario string) *Collector {
	return testCollectorWithProfile(t, scenario, "example")
}

func testCollectorWithProfile(t *testing.T, scenario, profile string) *Collector {
	t.Helper()
	bin, err := filepath.Abs(filepath.Join("..", "larkcli", "testdata", "fake-lark-cli.sh"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LARKCLI_FAKE_SCENARIO", scenario)
	now := func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }
	return langCollector(cli.New(cli.Config{Bin: bin, Profile: profile, Timeout: time.Second, Now: now}), now)
}

func inboxTestConnector(t *testing.T, scenario string) *Collector {
	t.Helper()
	c := testCollector(t, scenario)
	c.SetInboxSource("cli", nil)
	c.SetPollInterval(time.Minute)
	return c
}

func inboxThings(t *testing.T, c *Collector) map[string]wire.ConnectorInboxThing {
	t.Helper()
	items, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]wire.ConnectorInboxThing{}
	for _, item := range items {
		out[item.Thread] = item
	}
	return out
}

type inboxStateStore struct {
	raw      map[string]json.RawMessage
	puts     []string
	failKey  string
	writeErr error
}

func (s *inboxStateStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := s.raw[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *inboxStateStore) PutSetting(_ context.Context, key string, value any) error {
	s.puts = append(s.puts, key)
	if key == s.failKey {
		return s.writeErr
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if s.raw == nil {
		s.raw = make(map[string]json.RawMessage)
	}
	s.raw[key] = b
	return nil
}

func setReplyVisibility(t *testing.T, c *Collector, raw string) {
	t.Helper()
	if err := c.SetOptions(json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
}

func fakeReplyCalls(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
