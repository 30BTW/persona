package searchindex

import (
	"testing"
	"time"
)

func TestRetryWaitResetsRefusalWhenSearchVersionChanges(t *testing.T) {
	var x searchIndex
	x.init()
	k := searchKey{machine: "server", session: "logical"}
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	x.retry[k] = now.Add(time.Hour)
	x.refusal[k] = searchRefusal{version: 7, delay: time.Hour, key: "private_segment"}

	if wait, blocked := x.retryWait(k, 7, now); !blocked || wait != time.Hour {
		t.Fatalf("same version: wait=%s blocked=%v", wait, blocked)
	}
	if _, blocked := x.retryWait(k, 8, now); blocked {
		t.Fatal("a new search version kept the old refusal retry wait")
	}
	if _, ok := x.retry[k]; ok {
		t.Fatal("the version change left the retry deadline behind")
	}
	if _, ok := x.refusal[k]; ok {
		t.Fatal("the version change left the refusal backoff behind")
	}
}

func TestForgetRefusalsLeavesTransientRetries(t *testing.T) {
	c := &Component{}
	c.search.init()
	now := time.Now()
	permanent := searchKey{machine: "server", session: "retired"}
	transient := searchKey{machine: "server", session: "offline"}
	c.search.retry[permanent] = now.Add(time.Hour)
	c.search.refusal[permanent] = searchRefusal{version: 1, key: "retired"}
	c.search.retry[transient] = now.Add(time.Minute)

	c.ForgetRefusals()

	if _, ok := c.search.retry[permanent]; ok {
		t.Fatal("structural invalidation left the permanent retry deadline")
	}
	if _, ok := c.search.refusal[permanent]; ok {
		t.Fatal("structural invalidation left the refusal state")
	}
	if _, ok := c.search.retry[transient]; !ok {
		t.Fatal("structural invalidation cleared an unrelated transient retry")
	}
}
