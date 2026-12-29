package kb

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

//persona:layer testkit

func TestProjectCreateAtomicFirstWriteAndReplay(t *testing.T) {
	e := testEngine(t, nil)
	const slug = "alpha-core"
	u := UserUpdate{
		Create: new(true),
		OpID:   "550e8400-e29b-41d4-a716-446655440001",
		Update: Update{Name: "Alpha Core", Goal: "Ship atomic create", Note: "First note"},
	}
	id, err := e.ApplyUser(KindProject, slug, u)
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	if id != slug {
		t.Fatalf("id = %q, want %q", id, slug)
	}
	p, ok := e.Store.Project(slug)
	if !ok || p.Name != "Alpha Core" || p.Goal != "Ship atomic create" || p.Note != "First note" {
		t.Fatalf("created project = %+v, ok=%t", p, ok)
	}
	var rawFields map[string]json.RawMessage
	if found, err := readRegularJSONStrict(e.Store.entityPath(KindProject, slug), &rawFields); err != nil || !found {
		t.Fatalf("read meta.json: found=%t err=%v", found, err)
	}
	if rawFields[replayMetadataKey] == nil {
		t.Fatalf("meta.json missing %s marker", replayMetadataKey)
	}
	detail, err := e.Get(KindProject, slug, 0)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if bytes.Contains(detail.Meta, []byte(replayMetadataKey)) {
		t.Fatalf("Get leaked internal replay metadata: %s", detail.Meta)
	}

	// Subsequent ordinary edit must survive replay of the original create op_id.
	if _, err := e.ApplyUser(KindProject, slug, UserUpdate{Update: Update{Name: "Alpha Renamed", Note: "Updated note"}}); err != nil {
		t.Fatalf("later edit: %v", err)
	}
	beforeReplay, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
	if err != nil {
		t.Fatal(err)
	}
	id2, err := e.ApplyUser(KindProject, slug, u)
	if err != nil || id2 != slug {
		t.Fatalf("replay = %q, %v; want %q, nil", id2, err, slug)
	}
	afterReplay, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeReplay, afterReplay) {
		t.Fatalf("replay modified project metadata:\nbefore=%s\nafter=%s", beforeReplay, afterReplay)
	}
}

func TestProjectCreateExactCanonicalIDNoFuzzyMatch(t *testing.T) {
	e := testEngine(t, nil)
	if err := e.Store.PutProject(&Project{
		Slug:    "beta",
		Name:    "Alpha",
		Aliases: []string{"alpha", "Alpha Core"},
		Kind:    "short",
		Status:  "active",
	}); err != nil {
		t.Fatal(err)
	}
	betaBefore, err := os.ReadFile(e.Store.entityPath(KindProject, "beta"))
	if err != nil {
		t.Fatal(err)
	}

	// Exact canonical URL ID "alpha" must not fuzzy-match "beta" by name or alias.
	id, err := e.ApplyUser(KindProject, "alpha", UserUpdate{
		Create: new(true),
		OpID:   "op-exact-alpha",
		Update: Update{Name: "Alpha", Goal: "Distinct project"},
	})
	if err != nil || id != "alpha" {
		t.Fatalf("create alpha = %q, %v; want alpha, nil", id, err)
	}
	betaAfter, err := os.ReadFile(e.Store.entityPath(KindProject, "beta"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(betaBefore, betaAfter) {
		t.Fatal("creating alpha modified existing project beta")
	}

	// Creating the same canonical ID with a new op_id must conflict without touching alpha.
	alphaBefore, err := os.ReadFile(e.Store.entityPath(KindProject, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.ApplyUser(KindProject, "alpha", UserUpdate{
		Create: new(true),
		OpID:   "op-conflict-alpha",
		Update: Update{Name: "Completely Different", Goal: "Should not land"},
	})
	var existsErr *ProjectExistsError
	if !errors.As(err, &existsErr) || !errors.Is(err, ErrProjectExists) {
		t.Fatalf("expected ProjectExistsError, got %v", err)
	}
	if existsErr.Slug() != "alpha" || existsErr.Name() != "Alpha" {
		t.Fatalf("existsErr = (%q, %q), want (alpha, Alpha)", existsErr.Slug(), existsErr.Name())
	}
	alphaAfter, err := os.ReadFile(e.Store.entityPath(KindProject, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(alphaBefore, alphaAfter) {
		t.Fatal("conflicting create modified existing project alpha")
	}
	if _, statErr := os.Stat(e.Store.replayPath("op-conflict-alpha")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("fresh conflict should not write a replay receipt, stat err = %v", statErr)
	}

	// Existing merged project at canonical slug also conflicts without overwriting.
	if err := e.Store.PutProject(&Project{
		Slug:       "gamma",
		Name:       "Gamma Merged",
		Kind:       "short",
		Status:     "merged",
		MergedInto: "beta",
	}); err != nil {
		t.Fatal(err)
	}
	gammaBefore, err := os.ReadFile(e.Store.entityPath(KindProject, "gamma"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.ApplyUser(KindProject, "gamma", UserUpdate{
		Create: new(true),
		OpID:   "op-conflict-gamma",
		Update: Update{Name: "New Gamma"},
	})
	existsErr = nil
	if !errors.As(err, &existsErr) || existsErr.Slug() != "gamma" || existsErr.Name() != "Gamma Merged" {
		t.Fatalf("merged project create = %v, want ProjectExistsError(gamma, Gamma Merged)", err)
	}
	gammaAfter, err := os.ReadFile(e.Store.entityPath(KindProject, "gamma"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gammaBefore, gammaAfter) {
		t.Fatal("conflicting create modified merged project gamma")
	}
}

func TestProjectCreateValidationRejectsInvalidInputs(t *testing.T) {
	e := testEngine(t, nil)
	cases := []struct {
		name    string
		id      string
		update  UserUpdate
		wantErr error
	}{
		{
			name:    "missing_op_id",
			id:      "proj-missing-op",
			update:  UserUpdate{Create: new(true), Update: Update{Name: "Missing Op"}},
			wantErr: ErrProjectCreateOpIDRequired,
		},
		{
			name:    "blank_op_id",
			id:      "proj-blank-op",
			update:  UserUpdate{Create: new(true), OpID: "   ", Update: Update{Name: "Blank Op"}},
			wantErr: ErrProjectCreateOpIDRequired,
		},
		{
			name:    "control_char_op_id",
			id:      "proj-ctrl-op",
			update:  UserUpdate{Create: new(true), OpID: "op\n1", Update: Update{Name: "Ctrl Op"}},
			wantErr: ErrProjectCreateOpIDRequired,
		},
		{
			name:    "empty_id",
			id:      "",
			update:  UserUpdate{Create: new(true), OpID: "op-empty-id", Update: Update{Name: "Empty"}},
			wantErr: ErrFuzzyRefused,
		},
		{
			name:    "fuzzy_spaces_id",
			id:      "My Project",
			update:  UserUpdate{Create: new(true), OpID: "op-fuzzy-id", Update: Update{Name: "My Project"}},
			wantErr: ErrFuzzyRefused,
		},
		{
			name:    "uppercase_id",
			id:      "Alpha",
			update:  UserUpdate{Create: new(true), OpID: "op-upper-id", Update: Update{Name: "Alpha"}},
			wantErr: ErrFuzzyRefused,
		},
		{
			name:    "underscore_id",
			id:      "alpha_beta",
			update:  UserUpdate{Create: new(true), OpID: "op-under-id", Update: Update{Name: "Alpha"}},
			wantErr: ErrFuzzyRefused,
		},
		{
			name:    "too_long_id",
			id:      strings.Repeat("a", 41),
			update:  UserUpdate{Create: new(true), OpID: "op-long-id", Update: Update{Name: "Long"}},
			wantErr: ErrFuzzyRefused,
		},
		{
			name:   "merge_into",
			id:     "proj-merge",
			update: UserUpdate{Create: new(true), OpID: "op-merge", Update: Update{Name: "M", MergeInto: "other"}},
		},
		{
			name:   "unmerge_with_op",
			id:     "proj-unmerge",
			update: UserUpdate{Create: new(true), OpID: "op-unmerge", Unmerge: true, Update: Update{Name: "U"}},
		},
		{
			name:   "unmerge_without_op",
			id:     "proj-unmerge-no-op",
			update: UserUpdate{Create: new(true), Unmerge: true, Update: Update{Name: "U"}},
		},
		{
			name:   "log_line",
			id:     "proj-log",
			update: UserUpdate{Create: new(true), OpID: "op-log", Update: Update{Name: "L", Log: "progress"}},
		},
		{
			name:   "log_source",
			id:     "proj-source",
			update: UserUpdate{Create: new(true), OpID: "op-source", Update: Update{Name: "S", Source: "owner"}},
		},
		{
			name:   "summary",
			id:     "proj-summary",
			update: UserUpdate{Create: new(true), OpID: "op-summary", Update: Update{Name: "S", Summary: "text"}},
		},
		{
			name:   "chats_link",
			id:     "proj-chats",
			update: UserUpdate{Create: new(true), OpID: "op-chats", Update: Update{Name: "C", Chats: []string{"c1"}}},
		},
		{
			name:   "empty_chats_slice",
			id:     "proj-chats-empty",
			update: UserUpdate{Create: new(true), OpID: "op-chats-empty", Update: Update{Name: "C", Chats: []string{}}},
		},
		{
			name:   "people_link",
			id:     "proj-people",
			update: UserUpdate{Create: new(true), OpID: "op-people", Update: Update{Name: "P", People: []string{"p1"}}},
		},
		{
			name:   "projects_link",
			id:     "proj-projects",
			update: UserUpdate{Create: new(true), OpID: "op-projects", Update: Update{Name: "P", Projects: []string{"other"}}},
		},
		{
			name:   "remove_chats",
			id:     "proj-rem-chats",
			update: UserUpdate{Create: new(true), OpID: "op-rem-chats", Update: Update{Name: "R", RemoveChats: []string{"c1"}}},
		},
		{
			name:   "allow_people",
			id:     "proj-allow-people",
			update: UserUpdate{Create: new(true), OpID: "op-allow-people", AllowPeople: []string{"p1"}, Update: Update{Name: "A"}},
		},
		{
			name:   "parent_link",
			id:     "proj-parent",
			update: UserUpdate{Create: new(true), OpID: "op-parent", Parent: new("root"), Update: Update{Name: "P"}},
		},
		{
			name:   "milestone",
			id:     "proj-ms",
			update: UserUpdate{Create: new(true), OpID: "op-ms", Milestone: &MilestoneEdit{Title: new("M1")}, Update: Update{Name: "M"}},
		},
		{
			name:   "refresh",
			id:     "proj-refresh",
			update: UserUpdate{Create: new(true), OpID: "op-refresh", Refresh: true, Update: Update{Name: "R"}},
		},
		{
			name:   "republish_summary",
			id:     "proj-repub",
			update: UserUpdate{Create: new(true), OpID: "op-repub", RepublishSummary: true, Update: Update{Name: "R"}},
		},
		{
			name:   "source_urls",
			id:     "proj-urls",
			update: UserUpdate{Create: new(true), OpID: "op-urls", SourceURLs: []string{"https://example.com/p"}, Update: Update{Name: "U"}},
		},
		{
			name:   "ack_timeline",
			id:     "proj-ack",
			update: UserUpdate{Create: new(true), OpID: "op-ack", AckTimelineThrough: new(int64(10)), AckTimelineHash: "h", Update: Update{Name: "A"}},
		},
		{
			name:   "retire_memory",
			id:     "proj-retire",
			update: UserUpdate{Create: new(true), OpID: "op-retire", RetireMemory: []memoryRetire{{ID: "m1"}}, Update: Update{Name: "R"}},
		},
		{
			name:   "stable_identity",
			id:     "proj-ident",
			update: UserUpdate{Create: new(true), OpID: "op-ident", StableIdentity: []Handle{{Kind: HandleEmail, Value: "a@example.com"}}, Update: Update{Name: "I"}},
		},
		{
			name:   "invalid_status",
			id:     "proj-status",
			update: UserUpdate{Create: new(true), OpID: "op-status", Update: Update{Name: "S", Status: "merged"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.ApplyUser(KindProject, tc.id, tc.update)
			if err == nil {
				t.Fatalf("%s unexpectedly succeeded", tc.name)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s error = %v, want %v", tc.name, err, tc.wantErr)
			}
			if tc.id != "" && SafeID(tc.id) == tc.id {
				if _, ok := e.Store.Project(tc.id); ok {
					t.Fatalf("%s created project %q on disk", tc.name, tc.id)
				}
			}
			if tc.update.OpID != "" {
				if _, statErr := os.Stat(e.Store.replayPath(tc.update.OpID)); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("%s wrote replay receipt for rejected input: stat=%v", tc.name, statErr)
				}
			}
		})
	}
}

func TestProjectCreateConcurrentRaceSingleWinner(t *testing.T) {
	e := testEngine(t, nil)
	const slug = "shared-project"
	const workers = 8
	start := make(chan struct{})
	type outcome struct {
		idx int
		id  string
		err error
	}
	results := make(chan outcome, workers)
	updates := make([]UserUpdate, workers)
	for i := range workers {
		updates[i] = UserUpdate{
			Create: new(true),
			OpID:   "op-race-" + string(rune('a'+i)),
			Update: Update{
				Name: "Winner " + string(rune('A'+i)),
				Goal: "Goal " + string(rune('A'+i)),
				Note: "Note " + string(rune('A'+i)),
			},
		}
	}
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			id, err := e.ApplyUser(KindProject, slug, updates[idx])
			results <- outcome{idx: idx, id: id, err: err}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	winnerIdx := -1
	conflicts := 0
	var conflictNames []string
	for res := range results {
		if res.err == nil {
			if winnerIdx >= 0 {
				t.Fatalf("more than one winner: %d and %d", winnerIdx, res.idx)
			}
			if res.id != slug {
				t.Fatalf("winner id = %q, want %q", res.id, slug)
			}
			winnerIdx = res.idx
			continue
		}
		var existsErr *ProjectExistsError
		if !errors.As(res.err, &existsErr) {
			t.Fatalf("loser %d unexpected error: %v", res.idx, res.err)
		}
		if existsErr.Slug() != slug {
			t.Fatalf("loser %d slug = %q, want %q", res.idx, existsErr.Slug(), slug)
		}
		conflicts++
		conflictNames = append(conflictNames, existsErr.Name())
	}
	if winnerIdx < 0 || conflicts != workers-1 {
		t.Fatalf("winner=%d conflicts=%d, want 1 winner and %d conflicts", winnerIdx, conflicts, workers-1)
	}
	wantName := updates[winnerIdx].Name
	for _, got := range conflictNames {
		if got != wantName {
			t.Fatalf("conflict reported existing name %q, want winner name %q", got, wantName)
		}
	}
	p, ok := e.Store.Project(slug)
	if !ok {
		t.Fatal("winning project missing from store")
	}
	if p.Name != updates[winnerIdx].Name || p.Goal != updates[winnerIdx].Goal || p.Note != updates[winnerIdx].Note {
		t.Fatalf("stored project %+v does not match sole winner %+v", p, updates[winnerIdx].Update)
	}
}

func TestProjectCreateExclusiveWriteNeverOverwritesPipelineProject(t *testing.T) {
	e := testEngine(t, nil)
	const slug = "pipeline-owned"
	if err := e.Store.PutProject(&Project{
		Slug:   slug,
		Name:   "Pipeline Original",
		Goal:   "Keep intact",
		Kind:   "short",
		Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := replayPayload(KindProject, slug, UserUpdate{
		Create: new(true),
		OpID:   "op-direct-meta",
		Update: Update{Name: "Should Not Replace"},
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := e.Store.createProjectEntity(&Project{Slug: slug, Name: "Should Not Replace"}, "op-direct-meta", payload)
	var existsErr *ProjectExistsError
	if created || !errors.As(err, &existsErr) || existsErr.Slug() != slug || existsErr.Name() != "Pipeline Original" {
		t.Fatalf("createProjectEntity = (%t, %v), want (false, ProjectExistsError(%q, %q))", created, err, slug, "Pipeline Original")
	}
	after, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("createProjectEntity modified an existing pipeline project")
	}
}

func TestProjectCreateCrashRecoveryPendingAndMissingReceipts(t *testing.T) {
	t.Run("pending_receipt_recognizes_own_first_write", func(t *testing.T) {
		e := testEngine(t, nil)
		const slug = "recover-pending"
		u := UserUpdate{
			Create: new(true),
			OpID:   "op-recover-pending",
			Update: Update{Name: "Recover Pending", Goal: "Initial goal", Note: "Initial note"},
		}
		if id, err := e.ApplyUser(KindProject, slug, u); err != nil || id != slug {
			t.Fatalf("initial create = %q, %v", id, err)
		}
		receiptPath := e.Store.replayPath(u.OpID)
		var receipt opReplayEntry
		if ok, err := readRegularJSONStrict(receiptPath, &receipt); !ok || err != nil || !receipt.Completed {
			t.Fatalf("read completed receipt: ok=%t err=%v receipt=%+v", ok, err, receipt)
		}
		receipt.Completed, receipt.Result = false, ""
		if err := saveOpReplay(receiptPath, receipt); err != nil {
			t.Fatal(err)
		}
		reopenReplayStore(t, e)
		if _, err := e.ApplyUser(KindProject, slug, UserUpdate{Update: Update{Note: "Later edit"}}); err != nil {
			t.Fatalf("later edit: %v", err)
		}
		metaBefore, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
		if err != nil {
			t.Fatal(err)
		}

		changed := u
		changed.Goal = "Changed payload"
		if _, err := e.ApplyUser(KindProject, slug, changed); !errors.Is(err, ErrReplayPayloadConflict) {
			t.Fatalf("changed payload during recovery = %v, want ErrReplayPayloadConflict", err)
		}
		for range 2 {
			id, err := e.ApplyUser(KindProject, slug, u)
			if err != nil || id != slug {
				t.Fatalf("same-op recovery = %q, %v; want %q, nil", id, err, slug)
			}
		}
		metaAfter, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(metaBefore, metaAfter) {
			t.Fatal("recovery retry overwrote later project edits")
		}
		p, ok := e.Store.Project(slug)
		if !ok || p.Note != "Later edit" {
			t.Fatalf("project after recovery = %+v, ok=%t", p, ok)
		}
		receipt = opReplayEntry{}
		if ok, err := readRegularJSONStrict(receiptPath, &receipt); !ok || err != nil || !receipt.Completed || receipt.Result != slug {
			t.Fatalf("finalized receipt = ok=%t err=%v receipt=%+v", ok, err, receipt)
		}
	})

	t.Run("missing_receipt_recognizes_own_first_write", func(t *testing.T) {
		e := testEngine(t, nil)
		const slug = "recover-missing"
		u := UserUpdate{
			Create: new(true),
			OpID:   "op-recover-missing",
			Update: Update{Name: "Recover Missing", Goal: "Initial goal"},
		}
		if id, err := e.ApplyUser(KindProject, slug, u); err != nil || id != slug {
			t.Fatalf("initial create = %q, %v", id, err)
		}
		receiptPath := e.Store.replayPath(u.OpID)
		if err := os.Remove(receiptPath); err != nil {
			t.Fatal(err)
		}
		reopenReplayStore(t, e)
		if _, err := e.ApplyUser(KindProject, slug, UserUpdate{Update: Update{Note: "Post-crash edit"}}); err != nil {
			t.Fatalf("post-crash edit: %v", err)
		}
		metaBefore, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
		if err != nil {
			t.Fatal(err)
		}

		changed := u
		changed.Goal = "Tampered goal"
		if _, err := e.ApplyUser(KindProject, slug, changed); !errors.Is(err, ErrReplayPayloadConflict) {
			t.Fatalf("changed payload without receipt = %v, want ErrReplayPayloadConflict", err)
		}
		createFalse := u
		createFalse.Create = new(false)
		if _, err := e.ApplyUser(KindProject, slug, createFalse); !errors.Is(err, ErrReplayPayloadConflict) {
			t.Fatalf("create=false without receipt = %v, want ErrReplayPayloadConflict", err)
		}
		createOmitted := u
		createOmitted.Create = nil
		if _, err := e.ApplyUser(KindProject, slug, createOmitted); !errors.Is(err, ErrReplayPayloadConflict) {
			t.Fatalf("omitted create without receipt = %v, want ErrReplayPayloadConflict", err)
		}
		id, err := e.ApplyUser(KindProject, slug, u)
		if err != nil || id != slug {
			t.Fatalf("recovery without receipt = %q, %v; want %q, nil", id, err, slug)
		}
		metaAfter, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(metaBefore, metaAfter) {
			t.Fatal("missing-receipt recovery overwrote later project edits")
		}
		var receipt opReplayEntry
		if ok, err := readRegularJSONStrict(receiptPath, &receipt); !ok || err != nil || !receipt.Completed || receipt.Result != slug {
			t.Fatalf("reconstructed receipt = ok=%t err=%v receipt=%+v", ok, err, receipt)
		}
	})

	t.Run("pending_receipt_never_claims_another_creators_project", func(t *testing.T) {
		e := testEngine(t, nil)
		const slug = "other-owned"
		ownerA := UserUpdate{
			Create: new(true),
			OpID:   "op-owner-a",
			Update: Update{Name: "Owner A", Goal: "Belongs to A"},
		}
		if _, err := e.ApplyUser(KindProject, slug, ownerA); err != nil {
			t.Fatalf("owner A create: %v", err)
		}
		ownerB := UserUpdate{
			Create: new(true),
			OpID:   "op-owner-b",
			Update: Update{Name: "Owner B", Goal: "Must not claim A"},
		}
		sumB, err := replayPayload(KindProject, slug, ownerB)
		if err != nil {
			t.Fatal(err)
		}
		if err := saveOpReplay(e.Store.replayPath(ownerB.OpID), opReplayEntry{
			Version:       opReplayVersion,
			Payload:       sumB,
			ProjectTarget: &replayProjectTarget{Slug: slug, CreateOnly: true},
		}); err != nil {
			t.Fatal(err)
		}
		reopenReplayStore(t, e)
		before, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			_, err := e.ApplyUser(KindProject, slug, ownerB)
			var existsErr *ProjectExistsError
			if !errors.As(err, &existsErr) || existsErr.Slug() != slug || existsErr.Name() != "Owner A" {
				t.Fatalf("owner B retry = %v, want ProjectExistsError(%q, %q)", err, slug, "Owner A")
			}
		}
		after, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatal("owner B retry modified owner A project")
		}
		changedB := ownerB
		changedB.Name = "Changed B"
		if _, err := e.ApplyUser(KindProject, slug, changedB); !errors.Is(err, ErrReplayPayloadConflict) {
			t.Fatalf("reusing owner B op_id with different payload = %v, want ErrReplayPayloadConflict", err)
		}
	})
}

func TestProjectCreateOpIDReuseConflict(t *testing.T) {
	e := testEngine(t, nil)
	const opID = "op-reuse-conflict"
	first := UserUpdate{
		Create: new(true),
		OpID:   opID,
		Update: Update{Name: "Alpha", Goal: "Goal 1", Note: "Note 1"},
	}
	if id, err := e.ApplyUser(KindProject, "alpha", first); err != nil || id != "alpha" {
		t.Fatalf("first create = %q, %v", id, err)
	}
	alphaBefore, err := os.ReadFile(e.Store.entityPath(KindProject, "alpha"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.ApplyUser(KindProject, "beta", first); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("different target slug = %v, want ErrReplayPayloadConflict", err)
	}
	if _, ok := e.Store.Project("beta"); ok {
		t.Fatal("reused op_id created beta")
	}

	diffGoal := first
	diffGoal.Goal = "Goal 2"
	if _, err := e.ApplyUser(KindProject, "alpha", diffGoal); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("different goal = %v, want ErrReplayPayloadConflict", err)
	}

	createFalse := first
	createFalse.Create = new(false)
	if _, err := e.ApplyUser(KindProject, "alpha", createFalse); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("create=false with same op_id = %v, want ErrReplayPayloadConflict", err)
	}

	if _, err := e.ApplyUser(KindTopic, "alpha", first); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("different kind with same op_id = %v, want ErrReplayPayloadConflict", err)
	}
	if _, ok := e.Store.Topic("alpha"); ok {
		t.Fatal("reused op_id created topic alpha")
	}

	alphaAfter, err := os.ReadFile(e.Store.entityPath(KindProject, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(alphaBefore, alphaAfter) {
		t.Fatal("op_id reuse conflicts modified alpha")
	}
}

func TestProjectCreateReplayErrorCodeAndExclusiveFallback(t *testing.T) {
	if got := opReplayErrorCode(ErrReplayPayloadConflict); got != "kb_op_id_reused" {
		t.Fatalf("opReplayErrorCode(ErrReplayPayloadConflict) = %q, want kb_op_id_reused", got)
	}
	roundTrip := opReplayEntry{
		Completed: true,
		Error:     ErrReplayPayloadConflict.Error(),
		ErrorCode: opReplayErrorCode(ErrReplayPayloadConflict),
	}.replayError()
	if !errors.Is(roundTrip, ErrReplayPayloadConflict) {
		t.Fatalf("replayError() = %v, want ErrReplayPayloadConflict", roundTrip)
	}

	// A pending receipt whose payload conflicts with the on-disk create marker
	// records ErrorCode kb_op_id_reused and replays as ErrReplayPayloadConflict.
	e := testEngine(t, nil)
	const (
		slug = "marker-conflict"
		opID = "op-marker-conflict"
	)
	orig := UserUpdate{
		Create: new(true),
		OpID:   opID,
		Update: Update{Name: "Original", Goal: "Goal A"},
	}
	if _, err := e.ApplyUser(KindProject, slug, orig); err != nil {
		t.Fatalf("initial create: %v", err)
	}
	tampered := orig
	tampered.Goal = "Goal B"
	tamperedSum, err := replayPayload(KindProject, slug, tampered)
	if err != nil {
		t.Fatal(err)
	}
	receiptPath := e.Store.replayPath(opID)
	if err := saveOpReplay(receiptPath, opReplayEntry{
		Version:       opReplayVersion,
		Payload:       tamperedSum,
		ProjectTarget: &replayProjectTarget{Slug: slug, CreateOnly: true},
	}); err != nil {
		t.Fatal(err)
	}
	reopenReplayStore(t, e)
	if _, err := e.ApplyUser(KindProject, slug, tampered); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("pending marker mismatch = %v, want ErrReplayPayloadConflict", err)
	}
	var saved opReplayEntry
	if ok, err := readRegularJSONStrict(receiptPath, &saved); !ok || err != nil || !saved.Completed || saved.ErrorCode != "kb_op_id_reused" {
		t.Fatalf("saved receipt = ok=%t err=%v receipt=%+v, want completed kb_op_id_reused", ok, err, saved)
	}
	if _, err := e.ApplyUser(KindProject, slug, tampered); !errors.Is(err, ErrReplayPayloadConflict) {
		t.Fatalf("replayed marker mismatch = %v, want ErrReplayPayloadConflict", err)
	}

	// Direct check of the O_CREATE|O_EXCL fallback helper.
	target := filepath.Join(t.TempDir(), "meta.json")
	want := []byte("{\"slug\":\"fallback\"}\n")
	if err := writeFileCreateExcl(target, want); err != nil {
		t.Fatalf("writeFileCreateExcl first write: %v", err)
	}
	if err := writeFileCreateExcl(target, []byte("{\"slug\":\"overwrite\"}\n")); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("writeFileCreateExcl second write = %v, want fs.ErrExist", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("writeFileCreateExcl overwrote target: got %q want %q", got, want)
	}
}

func TestProjectCreateStateMachineRapid(t *testing.T) {
	rootDir := t.TempDir()
	slugPool := []string{"alpha", "beta", "gamma"}
	namePool := []string{"Alpha", "Beta", "Gamma", "Delta", "Epsilon"}
	goalPool := []string{"", "Ship milestone", "Keep state clean", "Isolate writes"}
	notePool := []string{"", "Initial note", "Revised note", "Carry forward"}

	checks := 0
	hits := map[string]int{}

	rapid.Check(t, func(rt *rapid.T) {
		checks++
		dir, err := os.MkdirTemp(rootDir, "rapid-*")
		if err != nil {
			rt.Fatal(err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		st, err := NewStore(dir)
		if err != nil {
			rt.Fatal(err)
		}
		e := &Engine{Store: st, Owner: "owner", Logf: func(string, ...any) {}}
		reopen := func() {
			ns, err := NewStore(dir)
			if err != nil {
				rt.Fatalf("reopen store: %v", err)
			}
			e.Store = ns
		}

		type projectModel struct {
			creatorOpID string
			name        string
			goal        string
			note        string
			metaBytes   []byte
		}
		type createOpModel struct {
			opID         string
			slug         string
			update       UserUpdate
			receiptState string
		}

		projects := map[string]*projectModel{}
		var createdOps []*createOpModel
		nextOpSeq := 0
		newOpID := func(prefix string) string {
			nextOpSeq++
			return fmt.Sprintf("op-%s-%d", prefix, nextOpSeq)
		}

		assertMetaUnchanged := func(slug, contextLabel string) {
			model, ok := projects[slug]
			if !ok {
				if _, exists := e.Store.Project(slug); exists {
					rt.Fatalf("%s: unexpected project %q created on disk", contextLabel, slug)
				}
				return
			}
			got, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
			if err != nil {
				rt.Fatalf("%s: read meta.json for %q: %v", contextLabel, slug, err)
			}
			if !bytes.Equal(got, model.metaBytes) {
				rt.Fatalf("%s: meta.json for %q was modified", contextLabel, slug)
			}
		}

		mutatePayload := func(step int, orig UserUpdate) UserUpdate {
			mutated := orig
			mode := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("mutate_mode_%d", step))
			switch mode {
			case 0:
				mutated.Name = orig.Name + " alt"
			case 1:
				mutated.Goal = orig.Goal + " alt"
			case 2:
				mutated.Note = orig.Note + " alt"
			default:
				mutated.Create = new(false)
			}
			return mutated
		}

		steps := rapid.IntRange(10, 18).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			var uncreatedSlugs []string
			var createdSlugs []string
			for _, slug := range slugPool {
				if _, ok := projects[slug]; ok {
					createdSlugs = append(createdSlugs, slug)
				} else {
					uncreatedSlugs = append(uncreatedSlugs, slug)
				}
			}
			var completedOps []*createOpModel
			var crashedOps []*createOpModel
			var onDiskReceiptOps []*createOpModel
			for _, op := range createdOps {
				switch op.receiptState {
				case "completed":
					completedOps = append(completedOps, op)
					onDiskReceiptOps = append(onDiskReceiptOps, op)
				case "pending":
					crashedOps = append(crashedOps, op)
					onDiskReceiptOps = append(onDiskReceiptOps, op)
				case "missing":
					crashedOps = append(crashedOps, op)
				}
			}

			var actions []string
			if len(uncreatedSlugs) > 0 {
				actions = append(actions, "create_new")
			}
			if len(createdSlugs) > 0 {
				actions = append(actions, "duplicate_conflict", "later_edit", "foreign_pending_conflict")
			}
			if len(completedOps) > 0 {
				actions = append(actions, "replay", "crash_pending", "crash_missing")
			}
			if len(crashedOps) > 0 {
				actions = append(actions, "recover_crashed")
			}
			if len(createdOps) > 0 {
				actions = append(actions, "reuse_payload")
			}
			if len(onDiskReceiptOps) > 0 {
				actions = append(actions, "reuse_target")
			}

			action := rapid.SampledFrom(actions).Draw(rt, fmt.Sprintf("action_%d", step))
			switch action {
			case "create_new":
				slug := rapid.SampledFrom(uncreatedSlugs).Draw(rt, fmt.Sprintf("create_slug_%d", step))
				name := rapid.SampledFrom(namePool).Draw(rt, fmt.Sprintf("create_name_%d", step))
				goal := rapid.SampledFrom(goalPool).Draw(rt, fmt.Sprintf("create_goal_%d", step))
				note := rapid.SampledFrom(notePool).Draw(rt, fmt.Sprintf("create_note_%d", step))
				opID := newOpID("create")
				u := UserUpdate{
					Create: new(true),
					OpID:   opID,
					Update: Update{Name: name, Goal: goal, Note: note},
				}
				id, err := e.ApplyUser(KindProject, slug, u)
				if err != nil || id != slug {
					rt.Fatalf("step %d create_new(%q): got (%q, %v), want (%q, nil)", step, slug, id, err, slug)
				}
				p, ok := e.Store.Project(slug)
				wantName := cmp.Or(oneLine(name), slug)
				if !ok || p.Name != wantName || p.Goal != oneLine(goal) || p.Note != oneLine(note) {
					rt.Fatalf("step %d create_new(%q): stored %+v ok=%t, want name=%q goal=%q note=%q", step, slug, p, ok, wantName, goal, note)
				}
				metaBytes, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
				if err != nil {
					rt.Fatalf("step %d read created meta: %v", step, err)
				}
				var receipt opReplayEntry
				if found, err := readRegularJSONStrict(e.Store.replayPath(opID), &receipt); !found || err != nil || !receipt.Completed || receipt.Result != slug {
					rt.Fatalf("step %d created receipt: found=%t err=%v receipt=%+v", step, found, err, receipt)
				}
				projects[slug] = &projectModel{
					creatorOpID: opID,
					name:        wantName,
					goal:        oneLine(goal),
					note:        oneLine(note),
					metaBytes:   metaBytes,
				}
				createdOps = append(createdOps, &createOpModel{
					opID:         opID,
					slug:         slug,
					update:       u,
					receiptState: "completed",
				})
				hits["create"]++

			case "duplicate_conflict":
				slug := rapid.SampledFrom(createdSlugs).Draw(rt, fmt.Sprintf("dup_slug_%d", step))
				opID := newOpID("dup")
				u := UserUpdate{
					Create: new(true),
					OpID:   opID,
					Update: Update{
						Name: rapid.SampledFrom(namePool).Draw(rt, fmt.Sprintf("dup_name_%d", step)),
						Goal: rapid.SampledFrom(goalPool).Draw(rt, fmt.Sprintf("dup_goal_%d", step)),
						Note: rapid.SampledFrom(notePool).Draw(rt, fmt.Sprintf("dup_note_%d", step)),
					},
				}
				_, err := e.ApplyUser(KindProject, slug, u)
				var existsErr *ProjectExistsError
				if !errors.As(err, &existsErr) || !errors.Is(err, ErrProjectExists) {
					rt.Fatalf("step %d duplicate_conflict(%q): got %v, want ProjectExistsError", step, slug, err)
				}
				if existsErr.Slug() != slug || existsErr.Name() != projects[slug].name {
					rt.Fatalf("step %d duplicate_conflict(%q): got (%q, %q), want (%q, %q)", step, slug, existsErr.Slug(), existsErr.Name(), slug, projects[slug].name)
				}
				assertMetaUnchanged(slug, fmt.Sprintf("step %d duplicate_conflict", step))
				if _, statErr := os.Stat(e.Store.replayPath(opID)); !errors.Is(statErr, os.ErrNotExist) {
					rt.Fatalf("step %d duplicate_conflict wrote receipt: stat=%v", step, statErr)
				}
				hits["duplicate_conflict"]++

			case "replay":
				op := rapid.SampledFrom(completedOps).Draw(rt, fmt.Sprintf("replay_op_%d", step))
				id, err := e.ApplyUser(KindProject, op.slug, op.update)
				if err != nil || id != op.slug {
					rt.Fatalf("step %d replay(%q, %q): got (%q, %v), want (%q, nil)", step, op.slug, op.opID, id, err, op.slug)
				}
				assertMetaUnchanged(op.slug, fmt.Sprintf("step %d replay", step))
				hits["replay"]++

			case "reuse_payload":
				op := rapid.SampledFrom(createdOps).Draw(rt, fmt.Sprintf("reuse_payload_op_%d", step))
				mutated := mutatePayload(step, op.update)
				_, err := e.ApplyUser(KindProject, op.slug, mutated)
				if !errors.Is(err, ErrReplayPayloadConflict) {
					rt.Fatalf("step %d reuse_payload(%q, state=%s): got %v, want ErrReplayPayloadConflict", step, op.slug, op.receiptState, err)
				}
				if code := opReplayErrorCode(err); code != "kb_op_id_reused" {
					rt.Fatalf("step %d reuse_payload error code = %q, want kb_op_id_reused", step, code)
				}
				assertMetaUnchanged(op.slug, fmt.Sprintf("step %d reuse_payload", step))
				hits["reuse_payload"]++

			case "reuse_target":
				op := rapid.SampledFrom(onDiskReceiptOps).Draw(rt, fmt.Sprintf("reuse_target_op_%d", step))
				var otherSlugs []string
				for _, slug := range slugPool {
					if slug != op.slug {
						otherSlugs = append(otherSlugs, slug)
					}
				}
				other := rapid.SampledFrom(otherSlugs).Draw(rt, fmt.Sprintf("reuse_target_slug_%d", step))
				_, err := e.ApplyUser(KindProject, other, op.update)
				if !errors.Is(err, ErrReplayPayloadConflict) {
					rt.Fatalf("step %d reuse_target(%q -> %q, state=%s): got %v, want ErrReplayPayloadConflict", step, op.slug, other, op.receiptState, err)
				}
				if code := opReplayErrorCode(err); code != "kb_op_id_reused" {
					rt.Fatalf("step %d reuse_target error code = %q, want kb_op_id_reused", step, code)
				}
				assertMetaUnchanged(op.slug, fmt.Sprintf("step %d reuse_target orig", step))
				assertMetaUnchanged(other, fmt.Sprintf("step %d reuse_target other", step))
				hits["reuse_target"]++

			case "later_edit":
				slug := rapid.SampledFrom(createdSlugs).Draw(rt, fmt.Sprintf("edit_slug_%d", step))
				editName := rapid.SampledFrom(namePool).Draw(rt, fmt.Sprintf("edit_name_%d", step))
				editGoal := fmt.Sprintf("Edited goal %d", step)
				editNote := fmt.Sprintf("Edited note %d", step)
				id, err := e.ApplyUser(KindProject, slug, UserUpdate{
					Update: Update{Name: editName, Goal: editGoal, Note: editNote},
				})
				if err != nil || id != slug {
					rt.Fatalf("step %d later_edit(%q): got (%q, %v)", step, slug, id, err)
				}
				metaBytes, err := os.ReadFile(e.Store.entityPath(KindProject, slug))
				if err != nil {
					rt.Fatalf("step %d read edited meta: %v", step, err)
				}
				model := projects[slug]
				model.name = editName
				model.goal = editGoal
				model.note = editNote
				model.metaBytes = metaBytes
				hits["later_edit"]++

			case "crash_pending":
				op := rapid.SampledFrom(completedOps).Draw(rt, fmt.Sprintf("crash_pending_op_%d", step))
				receiptPath := e.Store.replayPath(op.opID)
				var receipt opReplayEntry
				if found, err := readRegularJSONStrict(receiptPath, &receipt); !found || err != nil {
					rt.Fatalf("step %d crash_pending read receipt: found=%t err=%v", step, found, err)
				}
				receipt.Completed, receipt.Result = false, ""
				if err := saveOpReplay(receiptPath, receipt); err != nil {
					rt.Fatalf("step %d crash_pending save receipt: %v", step, err)
				}
				reopen()
				op.receiptState = "pending"

			case "crash_missing":
				op := rapid.SampledFrom(completedOps).Draw(rt, fmt.Sprintf("crash_missing_op_%d", step))
				if err := os.Remove(e.Store.replayPath(op.opID)); err != nil {
					rt.Fatalf("step %d crash_missing remove receipt: %v", step, err)
				}
				reopen()
				op.receiptState = "missing"

			case "recover_crashed":
				op := rapid.SampledFrom(crashedOps).Draw(rt, fmt.Sprintf("recover_op_%d", step))
				prevState := op.receiptState
				mutated := mutatePayload(step, op.update)
				if _, err := e.ApplyUser(KindProject, op.slug, mutated); !errors.Is(err, ErrReplayPayloadConflict) || opReplayErrorCode(err) != "kb_op_id_reused" {
					rt.Fatalf("step %d recover_crashed(%s) mutated payload = %v, want kb_op_id_reused", step, prevState, err)
				}
				assertMetaUnchanged(op.slug, fmt.Sprintf("step %d recover_crashed mutated", step))

				id, err := e.ApplyUser(KindProject, op.slug, op.update)
				if err != nil || id != op.slug {
					rt.Fatalf("step %d recover_crashed(%s) retry = (%q, %v), want (%q, nil)", step, prevState, id, err, op.slug)
				}
				assertMetaUnchanged(op.slug, fmt.Sprintf("step %d recover_crashed retry", step))
				var receipt opReplayEntry
				if found, err := readRegularJSONStrict(e.Store.replayPath(op.opID), &receipt); !found || err != nil || !receipt.Completed || receipt.Result != op.slug {
					rt.Fatalf("step %d recover_crashed(%s) finalized receipt: found=%t err=%v receipt=%+v", step, prevState, found, err, receipt)
				}
				op.receiptState = "completed"
				if prevState == "pending" {
					hits["recover_pending"]++
				} else {
					hits["recover_missing"]++
				}

			case "foreign_pending_conflict":
				slug := rapid.SampledFrom(createdSlugs).Draw(rt, fmt.Sprintf("foreign_slug_%d", step))
				foreignOpID := newOpID("foreign")
				foreignUpdate := UserUpdate{
					Create: new(true),
					OpID:   foreignOpID,
					Update: Update{Name: "Foreign Claim", Goal: "Should not claim"},
				}
				foreignSum, err := replayPayload(KindProject, slug, foreignUpdate)
				if err != nil {
					rt.Fatalf("step %d foreign payload: %v", step, err)
				}
				if err := saveOpReplay(e.Store.replayPath(foreignOpID), opReplayEntry{
					Version:       opReplayVersion,
					Payload:       foreignSum,
					ProjectTarget: &replayProjectTarget{Slug: slug, CreateOnly: true},
				}); err != nil {
					rt.Fatalf("step %d foreign save pending: %v", step, err)
				}
				reopen()
				for attempt := range 2 {
					_, err := e.ApplyUser(KindProject, slug, foreignUpdate)
					var existsErr *ProjectExistsError
					if !errors.As(err, &existsErr) || !errors.Is(err, ErrProjectExists) ||
						existsErr.Slug() != slug || existsErr.Name() != projects[slug].name {
						rt.Fatalf("step %d foreign attempt %d = %v, want ProjectExistsError(%q, %q)", step, attempt, err, slug, projects[slug].name)
					}
				}
				assertMetaUnchanged(slug, fmt.Sprintf("step %d foreign_pending_conflict", step))
				mutated := mutatePayload(step, foreignUpdate)
				if _, err := e.ApplyUser(KindProject, slug, mutated); !errors.Is(err, ErrReplayPayloadConflict) || opReplayErrorCode(err) != "kb_op_id_reused" {
					rt.Fatalf("step %d foreign mutated reuse = %v, want kb_op_id_reused", step, err)
				}
				assertMetaUnchanged(slug, fmt.Sprintf("step %d foreign_pending_conflict mutated", step))
				hits["foreign_pending_conflict"]++
			}
		}

		// End-of-sequence global invariants across all slugs and receipts.
		for _, slug := range slugPool {
			model, exists := projects[slug]
			p, ok := e.Store.Project(slug)
			if exists != ok {
				rt.Fatalf("final existence mismatch for %q: store=%t model=%t", slug, ok, exists)
			}
			if !exists {
				continue
			}
			if p.Name != model.name || p.Goal != model.goal || p.Note != model.note {
				rt.Fatalf("final project %q = %+v, want name=%q goal=%q note=%q", slug, p, model.name, model.goal, model.note)
			}
			assertMetaUnchanged(slug, "final")
			detail, err := e.Get(KindProject, slug, 0)
			if err != nil {
				rt.Fatalf("final Get(%q): %v", slug, err)
			}
			if bytes.Contains(detail.Meta, []byte(replayMetadataKey)) {
				rt.Fatalf("final Get(%q) exposed internal replay marker", slug)
			}
		}
		for _, op := range createdOps {
			if op.receiptState != "completed" {
				continue
			}
			var receipt opReplayEntry
			if found, err := readRegularJSONStrict(e.Store.replayPath(op.opID), &receipt); !found || err != nil || !receipt.Completed || receipt.Result != op.slug {
				rt.Fatalf("final completed receipt for %q: found=%t err=%v receipt=%+v", op.opID, found, err, receipt)
			}
		}
	})

	if t.Failed() {
		return
	}
	wantChecks := 100
	if f := flag.Lookup("rapid.checks"); f != nil {
		if n, err := strconv.Atoi(f.Value.String()); err == nil && n > 0 {
			wantChecks = n
		}
	}
	if testing.Short() {
		wantChecks = max(1, wantChecks/5)
	}
	if checks < wantChecks {
		t.Fatalf("rapid state machine executed %d checks, want at least %d", checks, wantChecks)
	}
	minHits := 5
	if testing.Short() || wantChecks < 100 {
		minHits = 1
	}
	for _, branch := range []string{
		"create",
		"replay",
		"duplicate_conflict",
		"reuse_payload",
		"reuse_target",
		"later_edit",
		"recover_pending",
		"recover_missing",
		"foreign_pending_conflict",
	} {
		if hits[branch] < minHits {
			t.Fatalf("branch %q hit %d times, want at least %d (hits=%v)", branch, hits[branch], minHits, hits)
		}
	}
}
