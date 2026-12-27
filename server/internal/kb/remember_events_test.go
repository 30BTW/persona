package kb

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestPublishRememberAndReadRefRoundTrip(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	now := time.Now().UTC()
	res, err := e.PutUserDoc(kbwire.DocWrite{
		ID: "remember-test-pref", Title: "Reply language", Summary: "Prefers Chinese",
		Body: "The owner prefers concise Chinese replies.", Tags: RememberTags,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.PublishRemember(string(res.ID)); err != nil {
		t.Fatal(err)
	}
	events, err := st.SourceEventReceipts(0, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%d err=%v", len(events), err)
	}
	ref := events[0].SourceRefs[0]
	if ref.Kind != kbwire.SourceRemember || string(ref.DocID) != "remember-test-pref" || ref.Revision != 1 {
		t.Fatalf("unexpected ref %+v", ref)
	}
	item, body, status, err := st.ReadRememberRef(ref)
	if err != nil || status != kbwire.SourceAvailable || item == nil || string(body) != "The owner prefers concise Chinese replies." {
		t.Fatalf("read ref status=%s err=%v body=%q item=%v", status, err, body, item != nil)
	}

	// A newer revision supersedes the old digest; the old ref reads as superseded.
	if _, err := e.PutUserDoc(kbwire.DocWrite{
		ID: "remember-test-pref", Title: "Reply language", Summary: "Prefers Chinese and bullets",
		Body: "The owner prefers concise Chinese replies with bullets.", Tags: RememberTags,
	}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := e.PublishRemember("remember-test-pref"); err != nil {
		t.Fatal(err)
	}
	if _, _, status, err := st.ReadRememberRef(ref); err != nil || status != kbwire.SourceSuperseded {
		t.Fatalf("old ref status=%s err=%v, want superseded", status, err)
	}
}

func TestPublishRememberRejectsNonRememberDocs(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	if _, err := e.PutUserDoc(kbwire.DocWrite{
		ID: "plain-doc", Title: "Plain", Body: "not a remember",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.PublishRemember("plain-doc"); err != ErrNotFound {
		t.Fatalf("PublishRemember plain doc err=%v, want ErrNotFound", err)
	}
}

func TestRememberRefValidation(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []kbwire.DurableSourceRef{
		{Kind: kbwire.SourceRemember, DocID: "", Revision: 1, Digest: "x"},
		{Kind: kbwire.SourceRemember, DocID: "bad/id", Revision: 1, Digest: "x"},
		{Kind: kbwire.SourceRemember, DocID: "remember-x", Revision: 0, Digest: "x"},
		{Kind: kbwire.SourceRemember, DocID: "remember-x", Revision: 1},
	} {
		_, _, status, err := st.ReadRememberRef(ref)
		if err != nil || status != kbwire.SourceUnverified {
			t.Fatalf("ref %+v status=%s err=%v, want unverified", ref, status, err)
		}
	}
}
