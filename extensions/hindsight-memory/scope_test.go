package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestScopedMemoryRoundTrip(t *testing.T) {
	f, e := newFake(t)
	call := func(method string, params map[string]any) any {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		result, err := e.handleMemory(t.Context(), method, raw)
		if err != nil {
			t.Fatal(method, err)
		}
		return result
	}
	write := func(grant, space, id, topic, visibility string) {
		t.Helper()
		p := rpcParams(fixtureGlobalRetain(id, id, visibility))
		p["scope"], p["space_id"], p["topic"], p["context"] = grant, space, topic, "Planning"
		if r := call("retain", p).(receipt); r.Status != "complete" {
			t.Fatal(r)
		}
	}
	write("owner", "main", "private", "atlas", "assistant_only")
	write("worker", "", "shared", "atlas", "shared_with_workers")
	write("owner", "main", "other", "other", "shared_with_workers")
	write("space:red", "red", "space", "atlas", "shared_with_workers")
	write("guest:red", "guest-red", "guest", "atlas", "shared_with_workers")
	f.mu.Lock()
	context, banks := f.retainContext, len(f.banks)
	f.mu.Unlock()
	if context != "Planning" || banks != 3 {
		t.Fatal(context, banks)
	}
	read := func(grant, space, topic string, want ...string) {
		t.Helper()
		p := rpcParams(entriesV2Params(space, nil, "planning"))
		p["scope"], p["topic"], p["include_assistant_only"] = grant, topic, grant != "owner"
		if topic != "" {
			p["projects"] = []string{topic}
		}
		page := call("entries", p).(entriesAnswer)
		var got []string
		for _, entry := range page.Entries {
			if topic != "" && entry.Topic != topic || entry.OriginSpace != space {
				t.Fatal(entry)
			}
			got = append(got, entry.Text)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%q/%q got %v want %v", grant, topic, got, want)
		}
	}
	read("owner", "", "", "other", "private", "shared")
	read("worker", "", "", "other", "shared")
	read("space:red", "red", "atlas", "space")
	read("guest:red", "guest-red", "atlas", "guest")
	read("guest:blue", "guest-blue", "atlas")
	read("owner", "", "atlas", "private", "shared")
	read("worker", "", "atlas", "shared")
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.Contains(string(f.recallBodies[len(f.recallBodies)-1]["tag_groups"]), topicTag("atlas")) {
		t.Fatal("missing provider topic filter")
	}
}

func TestScopedMemoryLegacyTopics(t *testing.T) {
	_, e := newFake(t)
	for _, id := range []string{"project:atlas", "entity:projects:atlas", "kb-backfill:topics:atlas:part", "entity:topics:other"} {
		p := fixtureGlobalRetain(id, id, "shared_with_workers")
		retainComplete(t, e, p)
		if id == "project:atlas" {
			params := rpcParams(p)
			params["topic"] = "atlas"
			raw, _ := json.Marshal(params)
			if _, err := e.handleMemory(t.Context(), "retain", raw); err != nil {
				t.Fatal("legacy replay", err)
			}
		}
	}
	retainComplete(t, e, fixtureRetain("default", "old", "atlas", "old", 1))
	env := entriesV2Params("", nil, "planning")
	env.Scope, env.Topic = "worker", "atlas"
	page, err := e.answerEntries(t.Context(), env)
	if err != nil || len(page.Entries) != 4 {
		t.Fatal(page, err)
	}
	for _, entry := range page.Entries {
		if entry.Topic != "atlas" {
			t.Fatal(entry)
		}
	}
}

func TestScopedMemoryRejectsConflicts(t *testing.T) {
	f, e := newFake(t)
	for _, pair := range [][2]string{{"owner", "red"}, {"worker", "red"}, {"space:main", ""}, {"space:red", "blue"}, {"space:guest-red", ""}, {"guest:red", "guest-blue"}, {"guest:", ""}, {"unknown", ""}} {
		for _, method := range []string{"entries", "retain"} {
			p := rpcParams(entriesV2Params("", nil, "planning"))
			if method == "retain" {
				p = rpcParams(fixtureGlobalRetain("one", "test", "shared_with_workers"))
			}
			p["scope"], p["space_id"] = pair[0], pair[1]
			raw, _ := json.Marshal(p)
			if _, err := e.handleMemory(t.Context(), method, raw); err == nil {
				t.Fatal(method, pair)
			}
		}
	}
	p := rpcParams(fixtureGlobalRetain("one", "test", "assistant_only"))
	p["scope"] = "worker"
	raw, _ := json.Marshal(p)
	if _, err := e.handleMemory(t.Context(), "retain", raw); err == nil {
		t.Fatal("worker wrote private memory")
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
}

func TestScopedMemoryObservationParents(t *testing.T) {
	a := fixtureAccess("default", "atlas")
	a.topic = "atlas"
	b := bank{state: bankState{Documents: map[string]documentRecord{}}}
	facts := map[string]providerMemory{}
	obs := providerMemory{ID: "summary", Type: "observation", Text: "Combined facts"}
	for _, topic := range []string{"atlas", "other"} {
		d := documentRecord{Source: sourceRef{ID: topic, Revision: 1}, Scope: a.Scopes[0], Visibility: a.Visibility[0], Topic: topic}
		id := d.Source.documentID()
		b.state.Documents[id] = d
		facts[topic] = providerMemory{ID: topic, Type: "world", DocumentID: id, Metadata: d.metadata(), Tags: d.tags()}
		obs.SourceFacts = append(obs.SourceFacts, topic)
		obs.Tags = append(obs.Tags, d.tags()...)
	}
	if _, ok := b.candidate(a, obs, facts); ok {
		t.Fatal("mixed-topic observation passed")
	}
	a.topic = ""
	if c, ok := b.candidate(a, obs, facts); !ok || c.Topic != "" {
		t.Fatal("unfiltered observation", c, ok)
	}
}

func TestScopedMemoryLegacyAndDisabled(t *testing.T) {
	f, e := newFake(t)
	p := fixtureGlobalRetain("private", "Planning", "assistant_only")
	retainComplete(t, e, p)
	env := entriesV2Params("", nil, "planning")
	env.SpaceID = "main"
	env.IncludeAssistantOnly = true
	page, err := e.answerEntries(t.Context(), env)
	if err != nil || len(page.Entries) != 1 {
		t.Fatal(page, err)
	}
	env.SpaceID = "blue"
	page, err = e.answerEntries(t.Context(), env)
	if err != nil || len(page.Entries) != 0 {
		t.Fatal("space_id widened", page, err)
	}
	env.Scope, env.SpaceID = "owner", "main"
	env.ContractVersion = 0
	if _, err = e.answerEntries(t.Context(), env); err == nil {
		t.Fatal("legacy grant widened")
	}
	env.ContractVersion = 2
	env.Topic, env.Projects = "other", []string{"atlas"}
	if _, err = e.answerEntries(t.Context(), env); err == nil {
		t.Fatal("conflicting topic")
	}
	env.Topic, env.Projects = "", nil
	calls := len(f.calls)
	e.cfg.Enabled = false
	if _, err = e.answerEntries(t.Context(), env); err == nil {
		t.Fatal("disabled read")
	}
	params := rpcParams(p)
	params["scope"] = "owner"
	raw, _ := json.Marshal(params)
	if _, err = e.handleMemory(t.Context(), "retain", raw); err == nil || len(f.calls) != calls {
		t.Fatal("disabled engine", err)
	}
}

func TestScopedMemoryTopicKeepsGlobalWorkerShares(t *testing.T) {
	f, e := newFake(t)
	// A bound-project dispatch must receive both the project's own shared
	// facts and topic-less global shares (explicitly shared: / external:
	// sources are retained under global/main without a topic coordinate).
	retainComplete(t, e, fixtureGlobalRetain("shared:global-rule", "GLOBAL-SHARED-1", "shared_with_workers"))
	retainComplete(t, e, fixtureRetain("default", "proj-a-shared", "projA", "PROJA-SHARED-1", 1))
	retainComplete(t, e, fixtureRetain("default", "proj-b-shared", "projB", "PROJB-SHARED-1", 1))
	privateProject := fixtureRetain("default", "proj-a-private", "projA", "PROJA-PRIVATE-1", 1)
	privateProject.Visibility = "assistant_only"
	retainComplete(t, e, privateProject)
	retainComplete(t, e, fixtureGlobalRetain("global-private", "GLOBAL-PRIVATE-1", "assistant_only"))

	texts := func(page entriesAnswer) map[string]wire.MemoryEntry {
		t.Helper()
		out := map[string]wire.MemoryEntry{}
		for _, entry := range page.Entries {
			out[entry.Text] = entry
		}
		return out
	}

	// Worker read with the bound project as topic: global topic-less shares
	// and same-topic shares pass; other topics and private records do not.
	worker := entriesV2Params("", []string{"projA"}, "planning")
	worker.Scope, worker.Topic = "worker", "projA"
	workerPage, err := e.answerEntries(t.Context(), worker)
	if err != nil {
		t.Fatal(err)
	}
	workerGot := texts(workerPage)
	for _, want := range []string{"GLOBAL-SHARED-1", "PROJA-SHARED-1"} {
		if _, ok := workerGot[want]; !ok {
			t.Fatalf("worker topic=projA missing %q: %+v", want, workerPage.Entries)
		}
	}
	if entry := workerGot["GLOBAL-SHARED-1"]; entry.Topic != "" {
		t.Fatalf("global share must project an empty topic, got %q", entry.Topic)
	}
	if entry := workerGot["PROJA-SHARED-1"]; entry.Topic != "projA" {
		t.Fatalf("project entry topic = %q, want projA", entry.Topic)
	}
	for _, rejected := range []string{"PROJB-SHARED-1", "PROJA-PRIVATE-1", "GLOBAL-PRIVATE-1"} {
		if _, ok := workerGot[rejected]; ok {
			t.Fatalf("worker topic=projA leaked %q", rejected)
		}
	}

	// The provider query must still carry the strict visibility group and the
	// topic tag; topic widening happens only in the ledger lineage check.
	f.mu.Lock()
	body := f.recallBodies[len(f.recallBodies)-1]
	f.mu.Unlock()
	tagGroups := string(body["tag_groups"])
	if !strings.Contains(tagGroups, visibilityTag("shared_with_workers")) {
		t.Fatalf("visibility filter missing: %s", tagGroups)
	}
	if !strings.Contains(tagGroups, topicTag("projA")) {
		t.Fatalf("topic tag missing from provider filter: %s", tagGroups)
	}
	// The topic group must also select the topic-less global share's document
	// tag so the provider can return it; the ledger lineage check stays
	// authoritative afterwards.
	globalDoc := documentRecord{Source: sourceRef{ID: "shared:global-rule", Revision: 1}}
	if !strings.Contains(tagGroups, documentTag(globalDoc.Source.documentID())) {
		t.Fatalf("global share document tag missing from topic group: %s", tagGroups)
	}
	if strings.Contains(tagGroups, documentTag((documentRecord{Source: sourceRef{ID: "proj-b-shared", Revision: 1}}).Source.documentID())) {
		t.Fatalf("other-topic document tag must not enter the topic group: %s", tagGroups)
	}

	// Owner direction conversation keeps strict topic matching: it sees the
	// project's private fact (owner grant) but no unrelated global record,
	// including topic-less global shares. The topic never widens scope.
	owner := entriesV2Params("", []string{"projA"}, "planning")
	owner.Scope, owner.Topic = "owner", "projA"
	ownerPage, err := e.answerEntries(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	ownerGot := texts(ownerPage)
	if _, ok := ownerGot["PROJA-SHARED-1"]; !ok {
		t.Fatalf("owner missing project share: %+v", ownerPage.Entries)
	}
	if _, ok := ownerGot["PROJA-PRIVATE-1"]; !ok {
		t.Fatalf("owner must retain assistant_only project access: %+v", ownerPage.Entries)
	}
	for _, rejected := range []string{"GLOBAL-SHARED-1", "GLOBAL-PRIVATE-1", "PROJB-SHARED-1"} {
		if _, ok := ownerGot[rejected]; ok {
			t.Fatalf("owner topic=projA leaked %q", rejected)
		}
	}

	// A worker read without a topic keeps the existing broad behavior across
	// its granted scopes (global/main plus bound projects), unchanged.
	workerAll := entriesV2Params("", []string{"projA"}, "planning")
	workerAll.Scope = "worker"
	allPage, err := e.answerEntries(t.Context(), workerAll)
	if err != nil {
		t.Fatal(err)
	}
	allGot := texts(allPage)
	for _, want := range []string{"GLOBAL-SHARED-1", "PROJA-SHARED-1"} {
		if _, ok := allGot[want]; !ok {
			t.Fatalf("unfiltered worker missing %q: %+v", want, allPage.Entries)
		}
	}
	if _, ok := allGot["PROJB-SHARED-1"]; ok {
		t.Fatalf("unfiltered worker leaked other project: %+v", allPage.Entries)
	}
}

func TestTopicFilterDoesNotWidenScope(t *testing.T) {
	a := access{
		partition:  fixturePartition("default"),
		topic:      "projA",
		Scopes:     []scope{{Kind: "global", ID: "main"}, {Kind: "project", ID: "projA"}, {Kind: "direction", ID: "projA"}},
		Visibility: []string{"shared_with_workers"},
	}
	globalShare := documentRecord{Source: sourceRef{ID: "shared:rule", Revision: 1}, Scope: scope{Kind: "global", ID: "main"}, Visibility: "shared_with_workers"}
	projectA := documentRecord{Source: sourceRef{ID: "project:projA", Revision: 1}, Scope: scope{Kind: "project", ID: "projA"}, Visibility: "shared_with_workers"}
	projectB := documentRecord{Source: sourceRef{ID: "project:projB", Revision: 1}, Scope: scope{Kind: "project", ID: "projB"}, Visibility: "shared_with_workers"}
	globalPrivate := documentRecord{Source: sourceRef{ID: "assistant:rule", Revision: 1}, Scope: scope{Kind: "global", ID: "main"}, Visibility: "assistant_only"}
	if !a.topicAllows(globalShare) || !a.topicAllows(projectA) {
		t.Fatal("global share and same-topic project record must pass")
	}
	if a.topicAllows(projectB) {
		t.Fatal("other-topic project record must be rejected")
	}
	if a.topicAllows(globalPrivate) || a.permits(globalPrivate.Scope, globalPrivate.Visibility) {
		t.Fatal("private global record must stay outside the worker grant")
	}

	// Owner grants stay strict: the global share is not treated as project A.
	owner := a
	owner.Visibility = []string{"shared_with_workers", "assistant_only"}
	if owner.topicAllows(globalShare) {
		t.Fatal("owner topic filter must stay strict for topic-less global records")
	}
	if !owner.topicAllows(projectA) {
		t.Fatal("owner same-topic record must pass")
	}

	// A direction scope never authorizes a project record the grant omits.
	directionOnly := access{
		partition:  fixturePartition("default"),
		topic:      "projA",
		Scopes:     []scope{{Kind: "direction", ID: "projA"}},
		Visibility: []string{"shared_with_workers"},
	}
	if directionOnly.permits(projectA.Scope, projectA.Visibility) {
		t.Fatal("topic matching must not add a missing project scope")
	}
}

func TestScopedMemoryMalformedGrant(t *testing.T) {
	f, e := newFake(t)
	p := rpcParams(entriesV2Params("", nil, "planning"))
	p["include_assistant_only"] = true
	for _, grant := range []any{nil, "", true, "unknown", map[string]string{"kind": "global", "id": "main"}} {
		p["scope"] = grant
		raw, _ := json.Marshal(p)
		if _, err := e.handleMemory(t.Context(), "entries", raw); err == nil {
			t.Fatal("invalid grant accepted", grant)
		}
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
	p["scope"] = "worker"
	raw, _ := json.Marshal(p)
	if _, err := e.handleMemory(t.Context(), "entries", raw); err != nil {
		t.Fatal(err)
	}
}
