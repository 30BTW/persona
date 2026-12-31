package configuration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

// This fixture supplies the storage/transaction boundary, as a real module does.
// Only the portable handler and validation run in the package under test.
type memoryProvider struct {
	mu     sync.Mutex
	doc    Document
	writes int
	err    error
}

func (p *memoryProvider) Read(context.Context) (Document, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	raw, _ := json.Marshal(p.doc)
	var copy Document
	_ = json.Unmarshal(raw, &copy)
	return copy, p.err
}

func (p *memoryProvider) Update(ctx context.Context, u Update) (Document, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	if p.err != nil {
		return Document{}, p.err
	}
	values, err := ApplyUpdate(p.doc, u)
	if err != nil {
		return Document{}, err
	}
	p.writes++
	p.doc.Values = values
	p.doc.Revision = fmt.Sprintf("revision-%d", p.writes+1)
	raw, _ := json.Marshal(p.doc)
	var copy Document
	_ = json.Unmarshal(raw, &copy)
	return copy, nil
}

func callHandler(h http.Handler, method, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, "/module/preferences", strings.NewReader(body)))
	return w
}

func TestHTTPReadPatchResetAndConflict(t *testing.T) {
	p := &memoryProvider{doc: example(t)}
	h := NewHandler(func(*http.Request) (Provider, error) { return p, nil })
	w := callHandler(h, "GET", "")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("read: %d %s", w.Code, w.Body.String())
	}
	var read Document
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || read.ID != p.doc.ID || len(read.Groups[0].Fields) != 9 {
		t.Fatalf("read: %#v %v", read, err)
	}
	w = callHandler(h, "PATCH", `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":true,"label":"Custom"}}`)
	if w.Code != 200 || p.writes != 1 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || read.Revision != "revision-2" || string(read.Values["label"]) != `"Custom"` || len(read.Values) != 9 {
		t.Fatalf("save must return the complete canonical snapshot: %#v %v", read, err)
	}
	w = callHandler(h, "PATCH", `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"label":"Lost update"}}`)
	if w.Code != 409 || p.writes != 1 || string(p.doc.Values["label"]) != `"Custom"` {
		t.Fatalf("stale write: %d %s", w.Code, w.Body.String())
	}
	w = callHandler(h, "PATCH", `{"schema_version":1,"id":"example-preferences","revision":"revision-2","reset":["label"]}`)
	if w.Code != 200 || string(p.doc.Values["label"]) != `"Preview"` || string(p.doc.Values["compact"]) != "true" {
		t.Fatalf("partial reset: %d %s", w.Code, w.Body.String())
	}
}

func TestHTTPRejectsMalformedAndInvalidUpdatesBeforeCommit(t *testing.T) {
	p := &memoryProvider{doc: example(t)}
	h := NewHandler(func(*http.Request) (Provider, error) { return p, nil })
	for _, c := range []struct {
		body string
		code int
	}{
		{"", 400}, {"null", 400}, {"{}", 400},
		{`{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":true},"typo":true}`, 400},
		{`{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":null,"reset":["label"]}`, 400},
		{`{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":true}} {}`, 400},
		{`{"schema_version":2,"id":"example-preferences","revision":"revision-1","changes":{"compact":true}}`, 400},
		{`{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":true,"layout":"unknown"}}`, 422},
		{`{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"managed":false}}`, 422},
		{`{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":null}}`, 422},
		{`{"schema_version":1,"id":"another-resource","revision":"revision-1","changes":{"compact":true}}`, 409},
		{strings.Repeat(" ", MaxBytes+1), 413},
	} {
		w := callHandler(h, "PATCH", c.body)
		if w.Code != c.code || p.writes != 0 || string(p.doc.Values["compact"]) != "false" {
			t.Fatalf("got %d, writes %d, body %.160s; request %.160s", w.Code, p.writes, w.Body.String(), c.body)
		}
	}
	w := callHandler(h, "PATCH", `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"label":""}}`)
	var failure Error
	if json.Unmarshal(w.Body.Bytes(), &failure) != nil || failure.Code != "configuration_invalid" || len(failure.FieldErrors) != 1 || failure.FieldErrors[0].ID != "label" || failure.FieldErrors[0].Code != "min_length" {
		t.Fatalf("field error was lost: %s", w.Body.String())
	}
	// Valid JSON numbers exceeding float64 range must reach CheckUpdate as field-level range errors (422), not 400.
	w = callHandler(h, "PATCH", `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"interval":1e9999999999}}`)
	failure = Error{}
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &failure) != nil || failure.Code != "configuration_invalid" || len(failure.FieldErrors) != 1 || failure.FieldErrors[0].ID != "interval" || failure.FieldErrors[0].Code != "range" {
		t.Fatalf("huge JSON number should return 422 range field error, got %d %s", w.Code, w.Body.String())
	}
}

func TestHTTPRevisionIsCheckedAtTheCommitBoundary(t *testing.T) {
	p := &memoryProvider{doc: example(t)}
	h := NewHandler(func(*http.Request) (Provider, error) { return p, nil })
	start := make(chan struct{})
	results := make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			results <- callHandler(h, "PATCH", `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":true}}`).Code
		}()
	}
	close(start)
	a, b := <-results, <-results
	if (a != 200 || b != 409) && (a != 409 || b != 200) {
		t.Fatalf("concurrent writers got %d and %d", a, b)
	}
	if p.writes != 1 {
		t.Fatalf("commits: %d", p.writes)
	}
}

func TestHTTPRejectsNonContractUpdateKeysBeforeCallingProvider(t *testing.T) {
	p := &memoryProvider{doc: example(t), err: errors.New("provider update should not be called")}
	h := NewHandler(func(*http.Request) (Provider, error) { return p, nil })
	for _, tc := range []struct {
		key, value string
	}{
		{"Schema_Version", "1"},
		{"ID", `"example-preferences"`},
		{"Revision", `"revision-1"`},
		{"Changes", `{"compact":true}`},
		{"RESET", `["label"]`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			body := fmt.Sprintf(`{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":true},%q:%s}`, tc.key, tc.value)
			w := callHandler(h, http.MethodPatch, body)
			var e Error
			if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Code != "configuration_bad_request" {
				t.Fatalf("got %d %s; want configuration_bad_request before calling Update", w.Code, w.Body)
			}
		})
	}
}

func TestHTTPAuthorizationAndFailureDoNotInventDefaults(t *testing.T) {
	p := &memoryProvider{doc: example(t)}
	h := NewHandler(func(*http.Request) (Provider, error) {
		return nil, &Error{Code: "configuration_forbidden"}
	})
	for _, method := range []string{"GET", "PATCH"} {
		w := callHandler(h, method, "")
		if w.Code != 403 || strings.Contains(w.Body.String(), "values") {
			t.Fatalf("authorization: %d %s", w.Code, w.Body.String())
		}
	}
	p.err = errors.New("private provider detail")
	h = NewHandler(func(*http.Request) (Provider, error) { return p, nil })
	w := callHandler(h, "GET", "")
	if w.Code != 503 || strings.Contains(w.Body.String(), "private provider detail") || strings.Contains(w.Body.String(), "values") {
		t.Fatalf("failure became defaults or leaked details: %d %s", w.Code, w.Body.String())
	}
	p.err = nil
	p.doc.Values["compact"] = []byte(`"bad"`)
	w = callHandler(h, "GET", "")
	if w.Code != 503 || strings.Contains(w.Body.String(), "values") {
		t.Fatalf("invalid snapshot published: %d %s", w.Code, w.Body.String())
	}
	w = callHandler(h, "DELETE", "")
	if w.Code != 405 || w.Header().Get("Allow") != "GET, PATCH" {
		t.Fatalf("method: %d %s", w.Code, w.Body.String())
	}
}

type languageWriter struct {
	*httptest.ResponseRecorder
	language i18n.Lang
}

func (w languageWriter) Lang() i18n.Lang { return w.language }

func TestHTTPErrorLocalization(t *testing.T) {
	seen := map[string]bool{}
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		w := languageWriter{httptest.NewRecorder(), lang}
		writeError(w, &Error{Code: "configuration_conflict"})
		var e Error
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Code != "configuration_conflict" || e.Message == "" || strings.Contains(e.Message, "configuration.") || seen[e.Message] {
			t.Fatalf("%s: %s, %v", lang, w.Body.String(), err)
		}
		seen[e.Message] = true
	}
}

func TestHTTPRejectsDuplicateKeysNullResetMissingVersionAndInvalidUTF8(t *testing.T) {
	p := &memoryProvider{doc: example(t), err: errors.New("provider update should not be called")}
	h := NewHandler(func(*http.Request) (Provider, error) { return p, nil })

	for _, tc := range []struct {
		name     string
		body     string
		wantCode string
	}{
		{
			name:     "duplicate top-level schema_version",
			body:     `{"schema_version":2,"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":true}}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "duplicate top-level changes null then object",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":null,"changes":{"compact":true}}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "duplicate key inside changes bad then valid",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":"bad","compact":true}}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "duplicate key inside changes both valid",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":false,"compact":true}}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "duplicate key via unicode escape inside changes",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":false,"\u0063ompact":true}}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "duplicate nested key inside change value",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"compact":{"a":1,"a":2}}}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "null element in reset array",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","reset":[null]}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "mixed valid and null element in reset array",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","reset":["label",null]}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "empty object missing schema_version",
			body:     `{}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "omitted schema_version",
			body:     `{"id":"example-preferences","revision":"revision-1","changes":{"compact":true}}`,
			wantCode: "configuration_bad_request",
		},
		{
			name:     "explicit unsupported schema_version zero",
			body:     `{"schema_version":0,"id":"example-preferences","revision":"revision-1","changes":{"compact":true}}`,
			wantCode: "configuration_version",
		},
		{
			name:     "explicit unsupported schema_version two",
			body:     `{"schema_version":2,"id":"example-preferences","revision":"revision-1","changes":{"compact":true}}`,
			wantCode: "configuration_version",
		},
		{
			name:     "invalid UTF-8 in string",
			body:     "{\"schema_version\":1,\"id\":\"example-preferences\",\"revision\":\"revision-1\",\"changes\":{\"label\":\"bad\xff\"}}",
			wantCode: "configuration_bad_request",
		},
		{
			name:     "excessively nested JSON value",
			body:     `{"schema_version":1,"id":"example-preferences","revision":"revision-1","changes":{"label":` + strings.Repeat("[", 80) + "1" + strings.Repeat("]", 80) + `}}`,
			wantCode: "configuration_bad_request",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := callHandler(h, http.MethodPatch, tc.body)
			var e Error
			if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Code != tc.wantCode {
				t.Fatalf("got status %d body %s; want 400 %s", w.Code, w.Body.String(), tc.wantCode)
			}
			if p.writes != 0 {
				t.Fatalf("provider received write on rejected request: %d", p.writes)
			}
		})
	}
}

func TestHTTPNilGuardsAndErrorFieldScoping(t *testing.T) {
	// Nil resolver must fail cleanly with 503 instead of panicking.
	w := callHandler(NewHandler(nil), http.MethodGet, "")
	var e Error
	if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Code != "configuration_unavailable" {
		t.Fatalf("nil resolver: got %d %s, want 503 configuration_unavailable", w.Code, w.Body.String())
	}

	// PATCH with nil r.Body must return 400 configuration_bad_request without panicking.
	p := &memoryProvider{doc: example(t), err: errors.New("provider update should not be called")}
	h := NewHandler(func(*http.Request) (Provider, error) { return p, nil })
	req := httptest.NewRequest(http.MethodPatch, "/module/preferences", nil)
	req.Body = nil
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	e = Error{}
	if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Code != "configuration_bad_request" {
		t.Fatalf("nil body: got %d %s, want 400 configuration_bad_request", w.Code, w.Body.String())
	}

	// Unrecognized error code or conflict carrying FieldErrors must not leak field_errors in HTTP response.
	for _, tc := range []struct {
		name       string
		err        *Error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "unrecognized code falls back to 503 without field_errors",
			err:        &Error{Code: "internal_custom", FieldErrors: []FieldError{{ID: "secret", Code: "bad"}}},
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "configuration_unavailable",
		},
		{
			name:       "conflict omits field_errors",
			err:        &Error{Code: "configuration_conflict", FieldErrors: []FieldError{{ID: "label", Code: "type"}}},
			wantStatus: http.StatusConflict,
			wantCode:   "configuration_conflict",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeError(rec, tc.err)
			var got Error
			if rec.Code != tc.wantStatus || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Code != tc.wantCode || len(got.FieldErrors) != 0 {
				t.Fatalf("got %d %s, want %d %s with no field_errors", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestValidStrictJSONNestingBoundary(t *testing.T) {
	nestArray := func(depth int, inner string) []byte {
		return []byte(strings.Repeat("[", depth) + inner + strings.Repeat("]", depth))
	}
	nestObject := func(depth int, inner string) []byte {
		if depth == 0 {
			return []byte(inner)
		}
		var b strings.Builder
		for i := range depth {
			if i == depth-1 {
				b.WriteString("{")
				if inner != "" {
					b.WriteString(`"leaf":`)
					b.WriteString(inner)
				}
			} else {
				b.WriteString(`{"a":`)
			}
		}
		b.WriteString(strings.Repeat("}", depth))
		return []byte(b.String())
	}

	for _, tc := range []struct {
		name string
		raw  []byte
		want bool
	}{
		{"64 nested empty arrays pass", nestArray(maxJSONDepth, ""), true},
		{"64 nested populated arrays pass", nestArray(maxJSONDepth, "1"), true},
		{"65 nested empty arrays fail", nestArray(maxJSONDepth+1, ""), false},
		{"65 nested populated arrays fail", nestArray(maxJSONDepth+1, "1"), false},
		{"64 nested empty objects pass", nestObject(maxJSONDepth, ""), true},
		{"64 nested populated objects pass", nestObject(maxJSONDepth, "1"), true},
		{"65 nested empty objects fail", nestObject(maxJSONDepth+1, ""), false},
		{"65 nested populated objects fail", nestObject(maxJSONDepth+1, "1"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validStrictJSON(tc.raw); got != tc.want {
				t.Fatalf("validStrictJSON(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestStrictJSONParserProperty(t *testing.T) {
	keyPool := []string{"alpha", "beta", "gamma", "delta"}

	escapeFirstASCII := func(k string) string {
		return fmt.Sprintf(`\u%04x%s`, k[0], k[1:])
	}

	rapid.Check(t, func(rt *rapid.T) {
		switch rapid.IntRange(0, 1).Draw(rt, "mode") {
		case 0:
			// Random nested objects and arrays verifying sibling/ancestor key reuse,
			// literal and unicode-escaped duplicate key detection, and trailing tokens.
			injectDup := rapid.Bool().Draw(rt, "injectDup")
			dupEscaped := rapid.Bool().Draw(rt, "dupEscaped")
			addTrailing := rapid.Bool().Draw(rt, "addTrailing")
			dupInjected := false

			var gen func(depth int, label string) string
			gen = func(depth int, label string) string {
				if depth >= 4 {
					return rapid.SampledFrom([]string{"1", `"v"`, "true", "null", "[]", "{}"}).Draw(rt, label+"_leaf")
				}
				switch rapid.IntRange(0, 2).Draw(rt, label+"_kind") {
				case 0: // scalar
					return rapid.SampledFrom([]string{"0", "1e9999999", `"text"`, "false", "null"}).Draw(rt, label+"_scalar")
				case 1: // array
					n := rapid.IntRange(0, 3).Draw(rt, label+"_alen")
					items := make([]string, n)
					for i := range n {
						items[i] = gen(depth+1, fmt.Sprintf("%s_a%d", label, i))
					}
					return "[" + strings.Join(items, ",") + "]"
				default: // object
					n := rapid.IntRange(0, len(keyPool)).Draw(rt, label+"_olen")
					perm := rapid.Permutation(keyPool).Draw(rt, label+"_keys")[:n]
					pairs := make([]string, 0, n+1)
					for i, k := range perm {
						val := gen(depth+1, fmt.Sprintf("%s_o%d", label, i))
						pairs = append(pairs, fmt.Sprintf("%q:%s", k, val))
					}
					if injectDup && !dupInjected && n > 0 {
						dupInjected = true
						dupKey := perm[rapid.IntRange(0, n-1).Draw(rt, label+"_dupIdx")]
						encodedKey := fmt.Sprintf("%q", dupKey)
						if dupEscaped {
							encodedKey = `"` + escapeFirstASCII(dupKey) + `"`
						}
						pairs = append(pairs, encodedKey+`:1`)
					}
					return "{" + strings.Join(pairs, ",") + "}"
				}
			}

			// Always wrap in a root object so duplicate injection can trigger when injectDup is true.
			n := rapid.IntRange(1, len(keyPool)).Draw(rt, "root_olen")
			perm := rapid.Permutation(keyPool).Draw(rt, "root_keys")[:n]
			pairs := make([]string, 0, n+1)
			for i, k := range perm {
				pairs = append(pairs, fmt.Sprintf("%q:%s", k, gen(1, fmt.Sprintf("r%d", i))))
			}
			if injectDup && !dupInjected {
				dupInjected = true
				dupKey := perm[rapid.IntRange(0, n-1).Draw(rt, "root_dupIdx")]
				encodedKey := fmt.Sprintf("%q", dupKey)
				if dupEscaped {
					encodedKey = `"` + escapeFirstASCII(dupKey) + `"`
				}
				pairs = append(pairs, encodedKey+`:true`)
			}
			raw := "{" + strings.Join(pairs, ",") + "}"
			if addTrailing {
				raw += rapid.SampledFrom([]string{" {}", " []", " 1", " null"}).Draw(rt, "trailing")
			}

			want := !dupInjected && !addTrailing
			if got := validStrictJSON([]byte(raw)); got != want {
				rt.Fatalf("validStrictJSON(%s) = %v, want %v (dup=%v trailing=%v)", raw, got, want, dupInjected, addTrailing)
			}

		default:
			// Generated nesting chains around maxJSONDepth (both empty and populated, mixed objects and arrays).
			depth := rapid.IntRange(maxJSONDepth-3, maxJSONDepth+3).Draw(rt, "depth")
			populated := rapid.Bool().Draw(rt, "populated")
			var open, closeBuf strings.Builder
			closers := make([]byte, depth)
			for i := range depth {
				if rapid.Bool().Draw(rt, fmt.Sprintf("obj_%d", i)) {
					if i == depth-1 && !populated {
						open.WriteString("{")
					} else {
						open.WriteString(`{"k":`)
					}
					closers[depth-1-i] = '}'
				} else {
					open.WriteString("[")
					closers[depth-1-i] = ']'
				}
			}
			if populated {
				open.WriteString("1")
			}
			closeBuf.Write(closers)
			raw := open.String() + closeBuf.String()
			want := depth <= maxJSONDepth
			if got := validStrictJSON([]byte(raw)); got != want {
				rt.Fatalf("validStrictJSON(depth=%d populated=%v) = %v, want %v", depth, populated, got, want)
			}
		}
	})
}
