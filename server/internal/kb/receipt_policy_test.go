package kb

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestDisabledWriterCreatesNoReceipts(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s} // no engine, no extension, no setting of any kind
	now := time.Now().UTC().Add(-time.Hour)
	const n = 200
	for i := range n {
		if _, err := e.Ingest(t.Context(), named("example"), SourceChat{ID: "thread", Kind: "group"}, []SourceMessage{{ID: fmt.Sprint(i), SenderName: "Example", Text: "hello", At: now.Add(time.Duration(i) * time.Second)}}); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := os.ReadDir(s.sourceEventPath())
	var size int64
	for _, f := range files {
		i, _ := f.Info()
		size += i.Size()
	}
	t.Logf("%d single-message ingests -> %d receipt files, %d bytes", n, len(files), size)
	if len(files) != 0 {
		t.Error("engine off still writes receipts")
	}
}

func TestRememberAgainAfterDelete(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: s}
	put := func(at time.Time) error {
		if _, err := e.PutUserDoc(DocWrite{ID: "remember-abc", Title: "T", Summary: "T", Body: "Same preference", Tags: RememberTags}, at); err != nil {
			return err
		}
		return e.PublishRemember("remember-abc")
	}
	now := time.Now().UTC()
	if err := put(now); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.entityPath(KindDoc, "remember-abc")); err != nil {
		t.Fatal(err)
	}
	s2, err := NewStore(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	e.Store = s2
	s = s2
	if _, ok := s.Item(KindDoc, "remember-abc"); ok {
		t.Fatal("not deleted")
	}
	err = put(now.Add(time.Minute))
	t.Logf("second remember of the same words after deletion: %v", err)
	if err != nil {
		t.Error("the owner cannot remember the same words again")
	}
}
