package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newRawReader(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/list/" || r.URL.Query().Get("category") == "highlight" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestMain clears ambient proxy credentials so redaction output is hermetic
// regardless of the machine or CI environment running the tests.
func TestMain(m *testing.M) {
	for _, key := range proxyEnvVars {
		_ = os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

func uiRequestFor(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
}

func findViewComponent(v *wire.View, match func(wire.Component) bool) *wire.Component {
	if v == nil {
		return nil
	}
	for si := range v.Sections {
		for ii := range v.Sections[si].Items {
			if match(v.Sections[si].Items[ii]) {
				return &v.Sections[si].Items[ii]
			}
		}
	}
	return nil
}

func viewComponentCount(v *wire.View) int {
	if v == nil {
		return 0
	}
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func decodeViewState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	var st pageState
	if err := json.Unmarshal([]byte(v.State), &st); err != nil {
		t.Fatalf("decode view state %q: %v", v.State, err)
	}
	return st
}

func markdownSectionOf(v *wire.View) *wire.Section {
	for i := range v.Sections {
		for _, title := range []string{textsFor("en").markdownTitle, textsFor("ja").markdownTitle, textsFor("zh-Hans").markdownTitle} {
			if v.Sections[i].Title == title {
				return &v.Sections[i]
			}
		}
	}
	return nil
}
