package runtime

import (
	"testing"
	"time"
)

func TestInboxCISharedEpisode(t *testing.T) {
	now := time.Now().UTC()
	r := activityLedger{Told: map[string]map[string]time.Time{"one": {"unit": now}}, Rowed: map[string]time.Time{"unit": now},
		Open: &openNotice{At: now, Checks: []string{"unit"}, Owner: "one", Filed: true, Handed: true}}
	look := func(at, passed time.Time) openNotice {
		r.observe(NewFailure("", at, []string{"unit"}).PassedAt(passed), "", true)
		return *r.Open
	}
	if got := look(now.Add(time.Second), now.Add(-time.Second)); got.Owner != "one" || !got.Handed {
		t.Fatal("second poll stole the receipt")
	}
	if got := look(now.Add(2*time.Second), now.Add(time.Second)); got.Owner != "" || got.Handed {
		t.Fatal("new failure lost")
	}
}
