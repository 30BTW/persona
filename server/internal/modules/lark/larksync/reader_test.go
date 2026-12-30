package larksync

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/lark/syncalgo"
	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// fill sets every field of v to a value of its own, so a field the conversion forgets shows.
func fill(v reflect.Value, n *int) {
	*n++
	switch v.Kind() {
	case reflect.String:
		v.SetString(fmt.Sprintf("v%d", *n))
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), n)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(k, n)
		fill(e, n)
		v.SetMapIndex(k, e)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(int64(*n), 0).UTC()))
			return
		}
		for i := range v.NumField() {
			fill(v.Field(i), n)
		}
	default:
		panic("reader_test: " + v.Kind().String())
	}
}

func filled[T any]() T {
	var v T
	n := 0
	fill(reflect.ValueOf(&v).Elem(), &n)
	return v
}

// A message and an index record reach the hub whole, and a record comes back as it went.
func TestReaderConversionsLoseNothing(t *testing.T) {
	m := filled[syncread.Message]()
	if got, want := fmt.Sprintf("%+v", hubMessage(m)), fmt.Sprintf("%+v", m); got != want {
		t.Errorf("message\n got %s\nwant %s", got, want)
	}
	rec := filled[larksyncwire.IndexRecord]()
	if got := hubRecord(readerRecord(rec)); !reflect.DeepEqual(got, rec) {
		t.Errorf("record %+v, want %+v", got, rec)
	}
}

// What a run hands over is, to the byte, what the hub's own types write: either sync reads the other's rows, and a
// document that did not change does not look changed.
func TestRunPayloadsAreTheHubs(t *testing.T) {
	d, m := filled[syncread.Doc](), filled[syncread.Message]()
	d.Kind, d.Signals = "docs", []string{syncread.SignalViewed, syncread.SignalAuthored}
	bare := syncread.Doc{Key: larksyncwire.KeyMinute + "m1", Kind: "meetings", Title: "t"}
	rows, chats, docs := syncrun.Rows(syncread.Binding{Key: "b", AccountID: "a"}, syncread.Result{
		Messages: []syncread.Message{m, {ID: "om_2", ChatID: m.ChatID}}, Docs: []syncread.Doc{d, bare}}, time.Unix(9, 0).UTC())
	if chats != 1 || docs != 2 || len(rows) != 3 {
		t.Fatalf("%d chats, %d docs, %d rows", chats, docs, len(rows))
	}
	for i, into := range []any{&connectorwire.ChatBatch{}, &kbwire.Item{}, &kbwire.Item{}} {
		dec := json.NewDecoder(bytes.NewReader(rows[i].Payload))
		dec.DisallowUnknownFields()
		if err := dec.Decode(into); err != nil {
			t.Fatal(err)
		}
		if own, err := json.Marshal(into); err != nil || !bytes.Equal(own, rows[i].Payload) {
			t.Errorf("row %d (%v)\n run %s\n hub %s", i, err, rows[i].Payload, own)
		}
	}
}

// A type of message or chat the sync does not know is handed on under the platform's own name, to the hub and to the
// knowledge base.
func TestUnknownMessageTypesAreKept(t *testing.T) {
	m := syncread.Message{ID: "om_1", ChatID: "oc_1", ChatType: "forum", ThreadID: "omt_1", SenderID: "cli_1", Type: "hologram", Text: "[hologram]",
		Files: []syncread.Attachment{{Ref: "b|om_1|k|scent", Kind: "scent"}}}
	got := hubMessage(m)
	if got.Type != "hologram" || got.ChatType != "forum" || got.SenderID != "cli_1" || got.Files[0].Kind != "scent" {
		t.Fatalf("%+v", got)
	}
	rows, chats, _ := syncrun.Rows(syncread.Binding{Key: "b"}, syncread.Result{Messages: []syncread.Message{m}}, time.Unix(9, 0).UTC())
	var batch connectorwire.ChatBatch
	if err := json.Unmarshal(rows[0].Payload, &batch); err != nil || chats != 1 {
		t.Fatal(chats, err)
	}
	if kept := batch.Messages[0]; batch.Chat.ID != "oc_1" || batch.Chat.Kind != "group" || kept.Type != "hologram" || kept.Text != "[hologram]" || kept.Media[0] != "b|om_1|k|scent" {
		t.Fatalf("%s", rows[0].Payload)
	}
}

// A failure passes between the hub and the shared reader whole, in both directions.
func TestReaderErrorConversionsLoseNothing(t *testing.T) {
	want := filled[larksyncwire.Error]()
	if got := hubError(readerError(&want)); !reflect.DeepEqual(got, error(&want)) {
		t.Fatalf("%+v, want %+v", got, &want)
	}
}

// Both sides decide alike whether content is new, whatever the index holds.
func TestReaderDecidesAsTheHub(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hash := rapid.SampledFrom([]string{"", "a", "b"})
		old := larksyncwire.IndexRecord{Revision: rapid.Int64Range(0, 3).Draw(t, "old"), BodyHash: hash.Draw(t, "oldHash")}
		ok, rev, h := rapid.Bool().Draw(t, "ok"), rapid.Int64Range(0, 3).Draw(t, "rev"), hash.Draw(t, "hash")
		if got, want := syncread.Decide(readerRecord(old), ok, rev, h), larksyncwire.Decide(old, ok, rev, h); got != want {
			t.Fatalf("reader %s, hub %s", got, want)
		}
	})
}

// A token that cannot be had stops the run with the hub's kind of error, so the binding is asked to authorize again
// rather than counted as failing. A platform's refusal and an attachment over the limit keep theirs too.
func TestReaderErrorsStayTheHubs(t *testing.T) {
	t.Setenv("PERSONA_TEST_LARKSYNC_UNTHROTTLED", "1")
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	syncreadtest.EmptyDocs(f)
	w := newServiceWorld(t)
	w.svc.newSyncer = func() reader { return syncread.NewSyncer(nil, clk.Now) }
	w.host.primaryApp.Domain = f.URL
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "tok", "ref", time.Hour)
	t.Setenv("PERSONA_LARKSYNC_SITES", fmt.Sprintf(`{%q:["personal.example.test"]}`, key))
	c := syncConnector{w.svc}
	f.Handle("/open-apis/im/v1/messages/om_1/resources/img_1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, connectorwire.ArchiveMediaMost+1))
	})
	if _, err := c.ArchiveMedia(t.Context(), key+"|om_1|img_1|image"); !errors.Is(err, botcard.ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	f.Handle("/open-apis/im/v1/messages/om_1/resources/img_1", func(w http.ResponseWriter, _ *http.Request) {
		syncreadtest.WriteCode(w, http.StatusUnauthorized, 99991668, "bad token")
	})
	var e *larksyncwire.Error
	if _, err := c.ArchiveMedia(t.Context(), key+"|om_1|img_1|image"); !errors.As(err, &e) || e.Kind != larksyncwire.ErrKindAuth {
		t.Fatalf("a refused token: %v", err)
	}

	w.advance(2 * time.Hour)
	w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
		return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "token", Msg: "gone"}
	}
	if err := w.svc.runSync(t.Context(), key); !errors.As(err, &e) || e.Kind != larksyncwire.ErrKindInvalidGrant {
		t.Fatalf("a lost grant: %v", err)
	}
	if b := w.binding(t, key); b.Health != larksyncwire.HealthNeedsReauth {
		t.Fatalf("health %s", b.Health)
	}
}

// A run judges a refused scope as the page does, whatever the platform's error names.
func TestScopeRulesAreTheHubs(t *testing.T) {
	names := append(larksyncwire.ScopesFor(larksyncwire.TierFull), "drive:drive:readonly", "drive:file:readonly", "sheets:spreadsheet:readonly",
		"bitable:app:readonly", "wiki:wiki:readonly", "minutes:minutes:readonly", "minutes:minute:download", "im:chat:readonly", "im:chat", "other:scope")
	for _, name := range names { // each on its own, so none depends on being drawn
		for _, tier := range []string{larksyncwire.TierDocs, larksyncwire.TierFull, ""} {
			if got, want := syncalgo.MissingScopesFromError(tier, name, nil), larksyncwire.MissingScopesFromError(tier, name, nil); !slices.Equal(got, want) {
				t.Errorf("%q names %v, the hub says %v", name, got, want)
			}
			if got, want := syncalgo.ScopesFor(tier), larksyncwire.ScopesFor(tier); !slices.Equal(got, want) {
				t.Fatalf("tier %q asks for %v, the hub for %v", tier, got, want)
			}
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		some := rapid.SliceOfN(rapid.SampledFrom(names), 0, 4)
		tier := rapid.SampledFrom([]string{larksyncwire.TierDocs, larksyncwire.TierFull}).Draw(t, "tier")
		text := strings.Join(some.Draw(t, "named"), rapid.SampledFrom([]string{" ", ", ", "x", "]["}).Draw(t, "between"))
		granted := some.Draw(t, "granted")
		if got, want := syncalgo.MissingScopesFromError(tier, text, granted), larksyncwire.MissingScopesFromError(tier, text, granted); !slices.Equal(got, want) {
			t.Fatalf("%q with %v granted names %v, the hub says %v", text, granted, got, want)
		}
	})
}
