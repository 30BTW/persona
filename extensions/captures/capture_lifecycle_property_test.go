package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type propertyClassifier struct {
	mu          sync.Mutex
	calls       int
	successes   int
	failures    int
	unavailable int
}

func (c *propertyClassifier) Classify(_ context.Context, capture Capture) (Classification, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	switch {
	case strings.HasPrefix(capture.Text, "fail:"):
		c.failures++
		return Classification{}, errors.New("model failed")
	case strings.HasPrefix(capture.Text, "health:"):
		c.successes++
		return Classification{
			Tagged: true, Title: "Health " + string(capture.ID),
			Categories: []Category{{Name: "health"}},
		}, nil
	case strings.HasPrefix(capture.Text, "removed:"):
		c.successes++
		return Classification{
			Tagged: true, Title: "Removed " + string(capture.ID),
			Categories: []Category{{Name: "finance", RemovedByUser: true}},
		}, nil
	default:
		c.successes++
		return Classification{Tagged: true, Title: "Safe " + string(capture.ID)}, nil
	}
}

func (c *propertyClassifier) totals() (calls, successes, failures int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, c.successes, c.failures
}

type propertyFiler struct {
	mu        sync.Mutex
	inner     *kbFiler
	successes int
	failures  int
}

func (f *propertyFiler) File(ctx context.Context, capture Capture) (string, error) {
	if strings.HasPrefix(capture.Text, "unfile:") {
		f.mu.Lock()
		f.failures++
		f.mu.Unlock()
		return "", errors.New("knowledge base write refused")
	}
	ref, err := f.inner.File(ctx, capture)
	f.mu.Lock()
	if err != nil {
		f.failures++
	} else {
		f.successes++
	}
	f.mu.Unlock()
	return ref, err
}

func (f *propertyFiler) totals() (successes, failures int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.successes, f.failures
}

type propertyNotifier struct {
	mu       sync.Mutex
	accepted int
	failed   int
}

func (n *propertyNotifier) NotifySorted(_ context.Context, capture Capture) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if strings.HasPrefix(capture.Text, "unnotify:") {
		n.failed++
		return errors.New("notify failed")
	}
	n.accepted++
	return nil
}

func (n *propertyNotifier) totals() (accepted, failed int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.accepted, n.failed
}

type lifecycleCapture struct {
	id      CaptureID
	op      OperationID
	secret  string
	text    string
	url     string
	hint    string
	removed map[string]bool
	last    Capture
	seen    bool
}

type lifecycleCoverage struct {
	created               int
	duplicateCreate       int
	classified            int
	failedClassification  int
	failedCap             int
	filed                 int
	fileFailed            int
	fileCap               int
	noticeScheduled       int
	noticeAccepted        int
	noticeFailed          int
	noticeDropped         int
	removedSeeded         int
	removedPreserved      int
	quickExecuted         int
	quickDuplicate        int
	quickConflict         int
	quickReceipt          int
	uiSaves               int
	uiDuplicates          int
	activeReads           int
	briefReads            int
	routineFactsChecks    int
	viewChecks            int
	quickSummaryChecks    int
	indexChecks           int
	privacyChecks         int
	cursorConflicts       int
	snapshotConflicts     int
	lostReplyRecovered    int
	commitConflictRetries int
	concurrentChecks      int
	sensitiveRows         int
	safeRows              int
	classifierSuccess     int
	classifierFailure     int
	filerSuccess          int
	filerFailure          int
	notifierSuccess       int
	notifierFailure       int
}

func (c *lifecycleCoverage) check(t *testing.T) {
	t.Helper()
	counts := map[string]int{
		"created": c.created, "duplicateCreate": c.duplicateCreate,
		"classified": c.classified, "failedClassification": c.failedClassification, "failedCap": c.failedCap,
		"filed": c.filed, "fileFailed": c.fileFailed, "fileCap": c.fileCap,
		"noticeScheduled": c.noticeScheduled, "noticeAccepted": c.noticeAccepted,
		"noticeFailed": c.noticeFailed, "noticeDropped": c.noticeDropped,
		"removedSeeded": c.removedSeeded, "removedPreserved": c.removedPreserved,
		"quickExecuted": c.quickExecuted, "quickDuplicate": c.quickDuplicate, "quickConflict": c.quickConflict,
		"quickReceipt": c.quickReceipt, "uiSaves": c.uiSaves, "uiDuplicates": c.uiDuplicates,
		"activeReads": c.activeReads, "briefReads": c.briefReads, "routineFactsChecks": c.routineFactsChecks,
		"viewChecks": c.viewChecks, "quickSummaryChecks": c.quickSummaryChecks,
		"indexChecks": c.indexChecks, "privacyChecks": c.privacyChecks,
		"cursorConflicts": c.cursorConflicts, "snapshotConflicts": c.snapshotConflicts,
		"lostReplyRecovered": c.lostReplyRecovered, "commitConflictRetries": c.commitConflictRetries,
		"concurrentChecks": c.concurrentChecks, "sensitiveRows": c.sensitiveRows, "safeRows": c.safeRows,
		"classifierSuccess": c.classifierSuccess, "classifierFailure": c.classifierFailure,
		"filerSuccess": c.filerSuccess, "filerFailure": c.filerFailure,
		"notifierSuccess": c.notifierSuccess, "notifierFailure": c.notifierFailure,
	}
	for name, count := range counts {
		if count == 0 {
			t.Fatalf("anti-vacuity gate failed: %s count == 0", name)
		}
	}
}

func refreshLifecycleOracles(t *testing.T, store *hubRecordStore, oracles []*lifecycleCapture, cov *lifecycleCoverage) {
	t.Helper()
	ctx := t.Context()
	scope := testRecordScope()
	for _, oracle := range oracles {
		capture, found, err := store.GetByOperation(ctx, scope, oracle.op)
		if err != nil || !found {
			t.Fatalf("read %s: found=%v err=%v", oracle.op, found, err)
		}
		if capture.ID != oracle.id {
			t.Fatalf("operation %s points at %s, want %s", oracle.op, capture.ID, oracle.id)
		}
		for _, category := range capture.Classification.Categories {
			if category.RemovedByUser && strings.EqualFold(strings.TrimSpace(category.Name), "finance") {
				oracle.removed["finance"] = true
			}
		}
		prev := oracle.last
		oracle.last = capture
		if !oracle.seen {
			oracle.seen = true
			continue
		}
		if capture.Attempts > prev.Attempts {
			cov.failedClassification += capture.Attempts - prev.Attempts
		}
		if prev.Status != StatusSorted && capture.Status == StatusSorted {
			cov.classified++
		}
		if prev.Status != StatusFailed && capture.Status == StatusFailed {
			cov.failedCap++
		}
		if prev.Status != StatusFiled && capture.Status == StatusFiled {
			cov.filed++
		}
		if capture.FileAttempts > prev.FileAttempts {
			cov.fileFailed += capture.FileAttempts - prev.FileAttempts
		}
		if prev.FileAttempts < maxFileAttempts && capture.FileAttempts >= maxFileAttempts {
			cov.fileCap++
		}
		switch {
		case prev.Notice == nil && capture.Notice != nil:
			cov.noticeScheduled++
		case prev.Notice != nil && capture.Notice == nil:
			if strings.HasPrefix(oracle.text, "unnotify:") {
				cov.noticeDropped++
			} else {
				cov.noticeAccepted++
			}
		case prev.Notice != nil && capture.Notice != nil && capture.Notice.Attempts > prev.Notice.Attempts:
			cov.noticeFailed += capture.Notice.Attempts - prev.Notice.Attempts
		}
	}
}

func checkLifecycleInvariants(
	t *testing.T,
	hub *statefulRecordHub,
	store *hubRecordStore,
	service *Service,
	program ext.Program,
	oracles []*lifecycleCapture,
	cov *lifecycleCoverage,
) {
	t.Helper()
	ctx := t.Context()
	refreshLifecycleOracles(t, store, oracles, cov)

	captures := hub.snapshot(recordCollectionCaptures)
	activeIndex := hub.snapshot(recordCollectionActive)
	pendingIndex := hub.snapshot(recordCollectionPending)
	filedIndex := hub.snapshot(recordCollectionFiled)
	operationsIndex := hub.snapshot(recordCollectionOperations)
	if len(captures) != len(oracles) || len(operationsIndex) != len(oracles) {
		t.Fatalf("row count mismatch: captures=%d operations=%d oracles=%d",
			len(captures), len(operationsIndex), len(oracles))
	}
	mainByID := make(map[string]Capture, len(captures))
	for key, row := range captures {
		capture, err := decodeCapture(*statefulWireRecord(row))
		if err != nil {
			t.Fatalf("decode capture %s: %v", key, err)
		}
		if string(capture.ID) != key {
			t.Fatalf("capture key %s holds id %s", key, capture.ID)
		}
		mainByID[key] = capture
		switch capture.Status {
		case StatusNew:
			if capture.Attempts >= maxSortAttempts || capture.FiledTo != nil {
				t.Fatalf("illegal new row: %+v", capture)
			}
		case StatusSorted:
			if capture.FiledTo != nil {
				t.Fatalf("sorted row already filed: %+v", capture)
			}
		case StatusFailed:
			if capture.Attempts != maxSortAttempts || capture.FiledTo != nil {
				t.Fatalf("illegal failed row: %+v", capture)
			}
		case StatusFiled:
			if capture.FiledTo == nil || capture.FiledTo.Ref == "" {
				t.Fatalf("filed row lacks reference: %+v", capture)
			}
		default:
			t.Fatalf("unknown status %q", capture.Status)
		}
		if capture.Attempts < 0 || capture.Attempts > maxSortAttempts {
			t.Fatalf("attempts out of range: %+v", capture)
		}
		if capture.FileAttempts < 0 || capture.FileAttempts > maxFileAttempts {
			t.Fatalf("file attempts out of range: %+v", capture)
		}
		if capture.Notice != nil {
			if capture.Notice.Attempts < 0 || capture.Notice.Attempts >= maxNoticeAttempts {
				t.Fatalf("notice attempts out of range: %+v", capture)
			}
			if capture.Status != StatusSorted && capture.Status != StatusFiled {
				t.Fatalf("notice on status %s: %+v", capture.Status, capture)
			}
		}
		_, inActive := activeIndex[key]
		_, inPending := pendingIndex[key]
		_, inFiled := filedIndex[key]
		if inActive != activeStatus(capture.Status) || inPending != (needsSorting(capture) || needsNotice(capture)) || inFiled != (capture.Status == StatusFiled) {
			t.Fatalf("index membership mismatch for %s status=%s: active=%v pending=%v filed=%v",
				key, capture.Status, inActive, inPending, inFiled)
		}
		for name, index := range map[string]map[string]statefulRecord{
			"active": activeIndex, "pending": pendingIndex, "filed": filedIndex,
		} {
			if row, ok := index[key]; ok {
				indexed, err := decodeCapture(*statefulWireRecord(row))
				if err != nil {
					t.Fatalf("decode %s index %s: %v", name, key, err)
				}
				if !reflect.DeepEqual(indexed, capture) {
					t.Fatalf("%s index copy differs for %s:\nindex=%+v\nmain=%+v", name, key, indexed, capture)
				}
			}
		}
	}
	for name, index := range map[string]map[string]statefulRecord{
		"active": activeIndex, "pending": pendingIndex, "filed": filedIndex,
	} {
		for key := range index {
			if _, ok := captures[key]; !ok {
				t.Fatalf("%s index holds orphan %s", name, key)
			}
		}
	}
	for _, oracle := range oracles {
		if _, ok := mainByID[string(oracle.id)]; !ok {
			t.Fatalf("oracle capture %s missing from store", oracle.id)
		}
		if _, ok := operationsIndex[string(oracle.op)]; !ok {
			t.Fatalf("oracle operation %s missing from index", oracle.op)
		}
	}
	cov.indexChecks++

	active, err := service.Active(ctx)
	if err != nil {
		t.Fatalf("Active: %v", err)
	}
	if active.Waiting != active.New+active.Sorted+active.Failed || active.Waiting != active.Sensitive+active.Safe || active.Safe != len(active.Entries) {
		t.Fatalf("active counts inconsistent: %+v", active)
	}
	cov.activeReads++

	brief, err := service.Brief(ctx, time.Time{})
	if err != nil {
		t.Fatalf("Brief: %v", err)
	}
	if brief.Waiting != active.Waiting || len(brief.Entries) > briefRowsMost {
		t.Fatalf("brief inconsistent with active: brief=%+v active=%+v", brief, active)
	}
	cov.briefReads++

	locales := []string{"en", "zh-Hans", "ja"}
	factsByLocale := map[string]wire.RoutineFactsResult{}
	for _, locale := range locales {
		facts, err := service.RoutineFacts(ctx, wire.RoutineFactsParams{Contribution: routineFactsID, Language: locale})
		if err != nil {
			t.Fatalf("RoutineFacts(%s): %v", locale, err)
		}
		raw, err := json.Marshal(facts)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateResult("routine_facts.collect", raw); err != nil {
			t.Fatalf("invalid routine facts (%s): %v\n%s", locale, err, raw)
		}
		factsByLocale[locale] = facts
		cov.routineFactsChecks++
	}

	var views []*wire.View
	for _, page := range []string{InboxPage, ActiveCard} {
		for _, locale := range []string{"en", "zh-Hans"} {
			view, err := program.UI[page].Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: page, Locale: locale,
			}})
			if err != nil {
				t.Fatalf("render %s (%s): %v", page, locale, err)
			}
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckViewJSON(raw); err != nil {
				t.Fatalf("invalid view %s (%s): %v\n%s", page, locale, err, raw)
			}
			views = append(views, view)
			cov.viewChecks++
		}
	}

	snapshotResult, err := service.quickSummary(ctx, &ext.ShortcutRequest{ShortcutRunParams: wire.ShortcutRunParams{
		Quick: &wire.QuickRequest{
			Mode: wire.QuickModeSnapshot,
			Caller: &wire.QuickCaller{
				DeviceID: "phone-1", Role: wire.QuickAudienceFull, Source: wire.QuickSourceShortcut,
				Installation: "installation-a", Owner: "owner-a",
			},
		},
	}})
	if err != nil {
		t.Fatalf("quickSummary: %v", err)
	}
	rawSnapshot, err := json.Marshal(snapshotResult)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.ValidateJSON("ShortcutResult", rawSnapshot); err != nil {
		t.Fatalf("invalid quick snapshot: %v\n%s", err, rawSnapshot)
	}
	metrics := map[string]int64{}
	for _, metric := range snapshotResult.Quick.Snapshot.Metrics {
		metrics[metric.ID] = metric.Value
	}
	if metrics["waiting"] != int64(active.Waiting) || metrics["new"] != int64(active.New) ||
		metrics["sensitive"] != int64(active.Sensitive) || metrics["safe"] != int64(active.Safe) {
		t.Fatalf("snapshot metrics %v disagree with active %+v", metrics, active)
	}
	cov.quickSummaryChecks++

	noticeTexts := map[string][2]string{}
	combinedRaw, err := json.Marshal(struct {
		Active  ActiveList
		Brief   Brief
		Facts   map[string]wire.RoutineFactsResult
		Views   []*wire.View
		Notices map[string][2]string
	}{active, brief, factsByLocale, views, noticeTexts})
	if err != nil {
		t.Fatal(err)
	}
	combined := string(combinedRaw)
	for _, oracle := range oracles {
		capture := mainByID[string(oracle.id)]
		if capture.Sensitive() {
			cov.sensitiveRows++
			if strings.Contains(combined, oracle.secret) {
				t.Fatalf("sensitive capture %s leaked secret %q into projections", capture.ID, oracle.secret)
			}
			for _, locale := range locales {
				_, body := noticeText(capture, locale)
				if strings.Contains(body, oracle.secret) {
					t.Fatalf("sensitive capture %s leaked into %s notice: %q", capture.ID, locale, body)
				}
			}
		} else {
			cov.safeRows++
		}
	}
	cov.privacyChecks++
}

func TestCaptureLifecycleBoundedStateMachineAcrossSeeds(t *testing.T) {
	seeds := []uint64{11, 23, 37, 41, 53, 67, 71, 83, 97, 101, 113, 127, 139, 149, 157, 173}
	if len(seeds) < 12 {
		t.Fatalf("property test needs at least 12 seeds, got %d", len(seeds))
	}
	for _, seed := range seeds {
		seed := seed
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			ctx := t.Context()
			rng := rand.New(rand.NewPCG(seed, seed*7919+13))
			hub := newStatefulRecordHub()
			hub.pageSize = 3
			hub.snapshotHigh = true
			store := newStatefulStore(t, hub)
			scope := testRecordScope()

			var clockUnix atomic.Int64
			clockUnix.Store(time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC).Unix())
			now := func() time.Time { return time.Unix(clockUnix.Add(1), 0).UTC() }

			classifier := &propertyClassifier{}
			kb := newMemoryKB()
			filer := &propertyFiler{inner: &kbFiler{kb: kb, locale: "en"}}
			notifier := &propertyNotifier{}
			service, err := NewService(scope, store,
				WithClock(now), WithCaptureIDs(idSequence()),
				WithClassifier(classifier), WithFiler(filer), WithNotifier(notifier))
			if err != nil {
				t.Fatal(err)
			}
			program := programWithService(service)

			cov := &lifecycleCoverage{}
			var oracles []*lifecycleCapture
			secretSeq := 0
			nextSecret := func() string {
				secretSeq++
				return fmt.Sprintf("SEC%06dTOKEN", secretSeq)
			}
			opSeq := 0
			nextOp := func(prefix string) OperationID {
				opSeq++
				return OperationID(fmt.Sprintf("%s-%06d-%06d", prefix, seed, opSeq))
			}
			addOracle := func(op OperationID, capture Capture, secret, text, url, hint string) *lifecycleCapture {
				oracle := &lifecycleCapture{
					id: capture.ID, op: op, secret: secret, text: text, url: url, hint: hint,
					removed: map[string]bool{}, last: capture, seen: true,
				}
				oracles = append(oracles, oracle)
				return oracle
			}
			createRetry := func(in CreateInput) (Receipt, error) {
				var receipt Receipt
				var createErr error
				for attempt := range 3 {
					receipt, createErr = service.Create(ctx, in)
					if createErr == nil || !isRecordConflict(createErr) || attempt == 2 {
						return receipt, createErr
					}
				}
				return receipt, createErr
			}
			quickRetry := func(req *ext.ShortcutRequest) (*wire.ShortcutResult, error) {
				var result *wire.ShortcutResult
				var quickErr error
				for attempt := range 3 {
					result, quickErr = service.quickSave(ctx, req)
					if quickErr == nil || !isRecordConflict(quickErr) || attempt == 2 {
						return result, quickErr
					}
				}
				return result, quickErr
			}
			createAndTrack := func(prefix string, withURL bool, hint string) *lifecycleCapture {
				op := nextOp("prop-create")
				secret := nextSecret()
				text := prefix + " " + secret + " note"
				url := ""
				if withURL {
					url = "https://example.com/" + secret + "/path"
				}
				in := CreateInput{
					ClientOperationID: string(op), Source: string(SourceWeb), Kind: string(KindText),
					Text: text, URL: url, SpaceHint: hint,
				}
				normalized, err := normalizeCreate(in)
				if err != nil {
					t.Fatalf("generated input invalid: %v", err)
				}
				receipt, err := createRetry(in)
				if err != nil || receipt.Duplicate || receipt.Status != StatusNew || receipt.ID == "" {
					t.Fatalf("Create = %+v err=%v", receipt, err)
				}
				capture, found, err := store.GetByOperation(ctx, scope, op)
				if err != nil || !found {
					t.Fatalf("read created capture: found=%v err=%v", found, err)
				}
				if capture.Text != normalized.Text || capture.URL != normalized.URL || capture.SpaceHint != normalized.SpaceHint {
					t.Fatalf("stored capture = %+v, normalized = %+v", capture, normalized)
				}
				cov.created++
				return addOracle(op, capture, secret, normalized.Text, normalized.URL, normalized.SpaceHint)
			}
			executeQuick := func(text string) (*lifecycleCapture, *wire.QuickReceipt, error) {
				op := nextOp("prop-quick")
				secret := nextSecret()
				fullText := text + " " + secret + " quick"
				req := captureQuickRequest(wire.QuickModeExecute, string(op), fullText, wire.QuickAudienceFull)
				result, err := quickRetry(req)
				if err != nil {
					return nil, nil, err
				}
				receipt := result.Quick.Receipt
				capture, found, err := store.GetByOperation(ctx, scope, op)
				if err != nil || !found {
					t.Fatalf("read quick capture: found=%v err=%v", found, err)
				}
				oracle := addOracle(op, capture, secret, capture.Text, "", "")
				cov.quickExecuted++
				return oracle, receipt, nil
			}
			saveViaUI := func(note string) *lifecycleCapture {
				op := nextOp("prop-ui")
				secret := nextSecret()
				values := map[string]string{"note": note + " " + secret + " ui", "link": ""}
				state := fmt.Sprintf(`{"operation":%q}`, string(op))
				result, err := program.UI[InboxPage].Action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
					Contribution: InboxPage, Action: actionSave, Locale: "en", State: state, UIVersion: 6, Values: values,
				}})
				if err != nil || result.View == nil || result.Toast != wordsFor("en").text("saved") {
					t.Fatalf("UI save = %+v err=%v", result, err)
				}
				raw, _ := json.Marshal(result.View)
				if err := wire.CheckViewJSON(raw); err != nil {
					t.Fatalf("invalid UI view: %v\n%s", err, raw)
				}
				capture, found, err := store.GetByOperation(ctx, scope, op)
				if err != nil || !found {
					t.Fatalf("read UI capture: found=%v err=%v", found, err)
				}
				cov.uiSaves++
				return addOracle(op, capture, secret, capture.Text, "", "")
			}

			steps := 45
			for step := range steps {
				action := rng.IntN(14)
				switch action {
				case 0, 1:
					prefixes := []string{"", "health:", "fail:", "removed:", "unfile:", "unnotify:"}
					prefix := prefixes[rng.IntN(len(prefixes))]
					hint := ""
					if rng.IntN(4) == 0 {
						hint = "home"
					}
					createAndTrack(prefix, rng.IntN(2) == 0, hint)
				case 2:
					if len(oracles) > 0 {
						target := oracles[rng.IntN(len(oracles))]
						receipt, err := createRetry(CreateInput{
							ClientOperationID: string(target.op), Source: string(SourceWeb), Kind: string(KindText),
							Text: "duplicate retry body",
						})
						if err != nil || !receipt.Duplicate || receipt.ID != target.id {
							t.Fatalf("step %d duplicate = %+v err=%v", step, receipt, err)
						}
						cov.duplicateCreate++
					}
				case 3:
					oracle, receipt, err := executeQuick("quick:")
					if err != nil || receipt == nil || receipt.Duplicate || string(oracle.id) != receipt.ReceiptID {
						t.Fatalf("step %d quick save = %+v err=%v", step, receipt, err)
					}
					if rng.IntN(2) == 0 {
						replay, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModeExecute, string(oracle.op), oracle.text, wire.QuickAudienceFull))
						if err != nil || !replay.Quick.Receipt.Duplicate || replay.Quick.Receipt.ReceiptID != receipt.ReceiptID {
							t.Fatalf("step %d quick replay = %+v err=%v", step, replay, err)
						}
						cov.quickDuplicate++
					}
					if rng.IntN(2) == 0 {
						_, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModeExecute, string(oracle.op), "different quick text", wire.QuickAudienceFull))
						if rpcCode(err) != "conflict" {
							t.Fatalf("step %d quick conflict err = %v", step, err)
						}
						cov.quickConflict++
					}
				case 4:
					for range 2 {
						batch, err := service.ClassifyPending(ctx, sortBatchMost)
						if err != nil {
							t.Fatalf("step %d ClassifyPending: %v", step, err)
						}
						if batch.Taken == 0 || batch.Failed > 0 {
							break
						}
					}
					refreshLifecycleOracles(t, store, oracles, cov)
				case 5:
					if len(oracles) > 0 {
						target := oracles[rng.IntN(len(oracles))]
						if !target.removed["finance"] {
							changed, err := store.SaveClassification(ctx, scope, target.id, Classification{
								Tagged: true, Title: "Tombstone " + string(target.id),
								Categories: []Category{{Name: "finance", RemovedByUser: true}},
							}, false, now())
							if err != nil {
								t.Fatalf("step %d seed tombstone: %v", step, err)
							}
							if changed {
								cov.removedSeeded++
							}
						} else {
							changed, err := store.SaveClassification(ctx, scope, target.id, Classification{
								Tagged: true, Title: "Live " + string(target.id),
								Categories: []Category{{Name: "Finance"}},
							}, false, now())
							if err != nil {
								t.Fatalf("step %d reclassify tombstone: %v", step, err)
							}
							if changed {
								row, _, err := store.GetByOperation(ctx, scope, target.op)
								if err != nil {
									t.Fatal(err)
								}
								for _, category := range row.VisibleCategories() {
									if strings.EqualFold(category.Name, "finance") {
										t.Fatalf("step %d resurrected removed category: %+v", step, row.Classification.Categories)
									}
								}
								cov.removedPreserved++
							}
						}
						refreshLifecycleOracles(t, store, oracles, cov)
					}
				case 6:
					if len(oracles) > 0 {
						target := oracles[rng.IntN(len(oracles))]
						if err := store.FailClassification(ctx, scope, target.id, now()); err != nil {
							t.Fatalf("step %d FailClassification: %v", step, err)
						}
						refreshLifecycleOracles(t, store, oracles, cov)
					}
				case 7:
					if _, err := service.FilePending(ctx, sortBatchMost); err != nil {
						t.Fatalf("step %d FilePending: %v", step, err)
					}
					refreshLifecycleOracles(t, store, oracles, cov)
				case 8:
					if _, err := service.DeliverNotices(ctx, sortBatchMost); err != nil {
						t.Fatalf("step %d DeliverNotices: %v", step, err)
					}
					refreshLifecycleOracles(t, store, oracles, cov)
				case 9:
					if len(oracles) > 0 {
						target := oracles[rng.IntN(len(oracles))]
						var to *FiledTo
						if rng.IntN(3) != 0 {
							to = &FiledTo{Ref: "docs/captures-" + string(target.id)}
						}
						if err := store.SettleFiling(ctx, scope, target.id, to, now()); err != nil {
							t.Fatalf("step %d SettleFiling: %v", step, err)
						}
						refreshLifecycleOracles(t, store, oracles, cov)
					}
				case 10:
					if len(oracles) > 0 {
						target := oracles[rng.IntN(len(oracles))]
						if err := store.SettleNotice(ctx, scope, target.id, rng.IntN(2) == 0); err != nil {
							t.Fatalf("step %d SettleNotice: %v", step, err)
						}
						refreshLifecycleOracles(t, store, oracles, cov)
					}
				case 11, 12:
					checkLifecycleInvariants(t, hub, store, service, program, oracles, cov)
				case 13:
					saveViaUI("ui:")
					refreshLifecycleOracles(t, store, oracles, cov)
				}
			}

			// Deterministic coverage tail: force each lifecycle transition and fault path at least once per seed.
			baseOracle := createAndTrack("", true, "home")
			duplicateReceipt, err := service.Create(ctx, CreateInput{
				ClientOperationID: string(baseOracle.op), Source: string(SourceWeb), Kind: string(KindText),
				Text: "forced duplicate body",
			})
			if err != nil || !duplicateReceipt.Duplicate || duplicateReceipt.ID != baseOracle.id {
				t.Fatalf("forced duplicate = %+v err=%v", duplicateReceipt, err)
			}
			cov.duplicateCreate++

			failOracle := createAndTrack("fail:", false, "")
			createAndTrack("health:", true, "")
			createAndTrack("", true, "")
			unfileOracle := createAndTrack("unfile:", false, "")
			unnotifyOracle := createAndTrack("unnotify:", false, "")
			refreshLifecycleOracles(t, store, oracles, cov)

			for range 32 {
				batch, err := service.ClassifyPending(ctx, sortBatchMost)
				if err != nil {
					t.Fatalf("forced ClassifyPending: %v", err)
				}
				refreshLifecycleOracles(t, store, oracles, cov)
				if batch.Taken == 0 {
					break
				}
			}
			if row, _, _ := store.GetByOperation(ctx, scope, failOracle.op); row.Status != StatusFailed || row.Attempts != maxSortAttempts {
				t.Fatalf("forced failed row = %+v", row)
			}

			for range 40 {
				if _, err := service.FilePending(ctx, sortBatchMost); err != nil {
					t.Fatalf("forced FilePending: %v", err)
				}
				refreshLifecycleOracles(t, store, oracles, cov)
				pendingFilings, err := store.PendingFilings(ctx, scope, 1)
				if err != nil {
					t.Fatalf("forced PendingFilings: %v", err)
				}
				if len(pendingFilings) == 0 {
					break
				}
			}
			if row, _, _ := store.GetByOperation(ctx, scope, unfileOracle.op); row.Status != StatusSorted || row.FileAttempts != maxFileAttempts {
				t.Fatalf("forced unfile row = %+v", row)
			}

			for range 40 {
				if _, err := service.DeliverNotices(ctx, sortBatchMost); err != nil {
					t.Fatalf("forced DeliverNotices: %v", err)
				}
				refreshLifecycleOracles(t, store, oracles, cov)
				pendingNotices, err := store.PendingNotices(ctx, scope, 1)
				if err != nil {
					t.Fatalf("forced PendingNotices: %v", err)
				}
				if len(pendingNotices) == 0 {
					break
				}
			}
			if row, _, _ := store.GetByOperation(ctx, scope, unnotifyOracle.op); row.Notice != nil {
				t.Fatalf("forced unnotify row still has notice: %+v", row)
			}

			tombstoneOracle := createAndTrack("tomb:", false, "")
			if changed, err := store.SaveClassification(ctx, scope, tombstoneOracle.id, Classification{
				Tagged: true, Title: "Tombstone " + string(tombstoneOracle.id),
				Categories: []Category{{Name: "finance", RemovedByUser: true}},
			}, false, now()); err != nil || !changed {
				t.Fatalf("forced tombstone seed changed=%v err=%v", changed, err)
			}
			cov.removedSeeded++
			refreshLifecycleOracles(t, store, oracles, cov)
			if changed, err := store.SaveClassification(ctx, scope, tombstoneOracle.id, Classification{
				Tagged: true, Title: "Live " + string(tombstoneOracle.id),
				Categories: []Category{{Name: "Finance"}},
			}, false, now()); err != nil || !changed {
				t.Fatalf("forced tombstone reclassify changed=%v err=%v", changed, err)
			}
			row, _, _ := store.GetByOperation(ctx, scope, tombstoneOracle.op)
			for _, category := range row.VisibleCategories() {
				if strings.EqualFold(category.Name, "finance") {
					t.Fatalf("forced tombstone resurrected: %+v", row.Classification.Categories)
				}
			}
			cov.removedPreserved++
			refreshLifecycleOracles(t, store, oracles, cov)

			// Quick action coverage: prepare, conflict, execute, replay and receipt.
			quickOp := nextOp("prop-quick-force")
			quickSecret := nextSecret()
			quickText := "forced quick " + quickSecret
			if prepared, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModePrepare, string(quickOp), quickText, wire.QuickAudienceFull)); err != nil || prepared.Quick == nil {
				t.Fatalf("forced prepare = %+v err=%v", prepared, err)
			}
			executed, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModeExecute, string(quickOp), quickText, wire.QuickAudienceFull))
			if err != nil || executed.Quick.Receipt.Duplicate {
				t.Fatalf("forced quick execute = %+v err=%v", executed, err)
			}
			if _, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModePrepare, string(quickOp), "other forced text", wire.QuickAudienceFull)); rpcCode(err) != "conflict" {
				t.Fatalf("forced prepare conflict err = %v", err)
			}
			cov.quickConflict++
			capture, found, err := store.GetByOperation(ctx, scope, quickOp)
			if err != nil || !found {
				t.Fatalf("read forced quick capture: found=%v err=%v", found, err)
			}
			addOracle(quickOp, capture, quickSecret, capture.Text, "", "")
			cov.quickExecuted++
			replayed, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModeExecute, string(quickOp), quickText, wire.QuickAudienceFull))
			if err != nil || !replayed.Quick.Receipt.Duplicate || replayed.Quick.Receipt.ReceiptID != executed.Quick.Receipt.ReceiptID {
				t.Fatalf("forced quick replay = %+v err=%v", replayed, err)
			}
			cov.quickDuplicate++
			receiptLookup, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModeReceipt, string(quickOp), "", wire.QuickAudienceFull))
			if err != nil || !receiptLookup.Quick.Receipt.Duplicate || receiptLookup.Quick.Receipt.ReceiptID != executed.Quick.Receipt.ReceiptID {
				t.Fatalf("forced quick receipt = %+v err=%v", receiptLookup, err)
			}
			cov.quickReceipt++
			if _, err := service.quickSave(ctx, captureQuickRequest(wire.QuickModeExecute, string(quickOp), "changed forced text", wire.QuickAudienceFull)); rpcCode(err) != "conflict" {
				t.Fatalf("forced quick conflict err = %v", err)
			}
			cov.quickConflict++
			refreshLifecycleOracles(t, store, oracles, cov)

			// UI action coverage: save and replay with the same state operation.
			uiOracle := saveViaUI("forced-ui:")
			uiState := fmt.Sprintf(`{"operation":%q}`, string(uiOracle.op))
			uiValues := map[string]string{"note": uiOracle.text, "link": ""}
			replayUI, err := program.UI[InboxPage].Action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: InboxPage, Action: actionSave, Locale: "en", State: uiState, UIVersion: 6, Values: uiValues,
			}})
			if err != nil || replayUI.View == nil || replayUI.Toast != wordsFor("en").text("duplicate") {
				t.Fatalf("forced UI replay = %+v err=%v", replayUI, err)
			}
			cov.uiDuplicates++
			refreshLifecycleOracles(t, store, oracles, cov)

			// Lost commit reply on Create is reconciled by retrying the same operation id.
			lostOp := nextOp("prop-lost")
			lostSecret := nextSecret()
			lostText := "lost " + lostSecret + " note"
			hub.lostReplies = 1
			if _, err := service.Create(ctx, CreateInput{
				ClientOperationID: string(lostOp), Source: string(SourceWeb), Kind: string(KindText), Text: lostText,
			}); err == nil {
				t.Fatal("Create acknowledged a lost commit reply")
			}
			lostReceipt, err := service.Create(ctx, CreateInput{
				ClientOperationID: string(lostOp), Source: string(SourceWeb), Kind: string(KindText), Text: lostText,
			})
			if err != nil || !lostReceipt.Duplicate {
				t.Fatalf("lost reply retry = %+v err=%v", lostReceipt, err)
			}
			capture, found, err = store.GetByOperation(ctx, scope, lostOp)
			if err != nil || !found {
				t.Fatalf("read lost reply capture: found=%v err=%v", found, err)
			}
			addOracle(lostOp, capture, lostSecret, capture.Text, "", "")
			cov.lostReplyRecovered++
			refreshLifecycleOracles(t, store, oracles, cov)

			// A single injected commit conflict is retried inside the store update.
			conflictOracle := createAndTrack("conflict:", false, "")
			conflictsBefore := hub.commitConflictHits
			hub.commitConflicts = 1
			if changed, err := store.SaveClassification(ctx, scope, conflictOracle.id, Classification{
				Tagged: true, Title: "Conflict " + string(conflictOracle.id),
			}, false, now()); err != nil || !changed {
				t.Fatalf("conflict retry changed=%v err=%v", changed, err)
			}
			if hub.commitConflictHits-conflictsBefore != 1 {
				t.Fatalf("commit conflicts consumed = %d, want 1", hub.commitConflictHits-conflictsBefore)
			}
			cov.commitConflictRetries++
			refreshLifecycleOracles(t, store, oracles, cov)

			// Cursor and snapshot conflicts are retried by the store scan.
			for hub.count(recordCollectionActive) <= hub.pageSize {
				createAndTrack("", false, "")
			}
			refreshLifecycleOracles(t, store, oracles, cov)
			staleBefore := hub.cursorConflicts
			hub.staleCursorConflicts = 1
			if _, err := service.Active(ctx); err != nil {
				t.Fatalf("Active after stale cursor: %v", err)
			}
			if hub.cursorConflicts-staleBefore != 1 {
				t.Fatalf("stale cursor conflicts = %d, want 1", hub.cursorConflicts-staleBefore)
			}
			cov.cursorConflicts++
			snapshotBefore := hub.cursorConflicts
			hub.invalidateAfterPage = 1
			if _, err := service.Active(ctx); err != nil {
				t.Fatalf("Active after snapshot move: %v", err)
			}
			if hub.cursorConflicts-snapshotBefore != 1 {
				t.Fatalf("snapshot conflicts = %d, want 1", hub.cursorConflicts-snapshotBefore)
			}
			cov.snapshotConflicts++

			// Final invariant pass and service counters.
			checkLifecycleInvariants(t, hub, store, service, program, oracles, cov)
			_, classifierSuccess, classifierFailure := classifier.totals()
			filerSuccess, filerFailure := filer.totals()
			notifierSuccess, notifierFailure := notifier.totals()
			cov.classifierSuccess = classifierSuccess
			cov.classifierFailure = classifierFailure
			cov.filerSuccess = filerSuccess
			cov.filerFailure = filerFailure
			cov.notifierSuccess = notifierSuccess
			cov.notifierFailure = notifierFailure

			// Concurrent readers and writers against a fresh hub under -race.
			concurrentHub := newStatefulRecordHub()
			concurrentStore := newStatefulStore(t, concurrentHub)
			concurrentService, err := NewService(scope, concurrentStore,
				WithClock(now), WithCaptureIDs(idSequence()))
			if err != nil {
				t.Fatal(err)
			}
			concurrentProgram := programWithService(concurrentService)
			const workers = 4
			const iterations = 4
			var wg sync.WaitGroup
			errs := make(chan error, workers*iterations*4)
			for worker := range workers {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					for i := range iterations {
						op := fmt.Sprintf("conc-op-%02d-%02d-%06d", worker, i, seed)
						if _, err := concurrentService.Create(ctx, CreateInput{
							ClientOperationID: op, Source: string(SourceWeb), Kind: string(KindText),
							Text: fmt.Sprintf("concurrent %d %d %d", worker, i, seed),
						}); err != nil {
							errs <- err
							return
						}
						quickOp := fmt.Sprintf("conc-quick-%02d-%02d-%06d", worker, i, seed)
						if _, err := concurrentService.quickSave(ctx, captureQuickRequest(wire.QuickModeExecute, quickOp, fmt.Sprintf("quick %d %d", worker, i), wire.QuickAudienceFull)); err != nil {
							errs <- err
							return
						}
						if _, err := concurrentService.Active(ctx); err != nil {
							errs <- err
							return
						}
						if _, err := concurrentService.Brief(ctx, time.Time{}); err != nil {
							errs <- err
							return
						}
						if _, err := concurrentService.quickSummary(ctx, &ext.ShortcutRequest{ShortcutRunParams: wire.ShortcutRunParams{
							Quick: &wire.QuickRequest{
								Mode: wire.QuickModeSnapshot,
								Caller: &wire.QuickCaller{
									DeviceID: "phone-1", Role: wire.QuickAudienceFull, Source: wire.QuickSourceShortcut,
									Installation: "installation-a", Owner: "owner-a",
								},
							},
						}}); err != nil {
							errs <- err
							return
						}
						if _, err := concurrentProgram.UI[InboxPage].Render(ctx, &ext.UIRequest{UIParams: wire.UIParams{
							Contribution: InboxPage, Locale: "en",
						}}); err != nil {
							errs <- err
							return
						}
					}
				}(worker)
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatalf("concurrent worker: %v", err)
			}
			totalConcurrent := workers * iterations * 2
			if concurrentHub.count(recordCollectionCaptures) != totalConcurrent ||
				concurrentHub.count(recordCollectionActive) != totalConcurrent ||
				concurrentHub.count(recordCollectionPending) != totalConcurrent ||
				concurrentHub.count(recordCollectionOperations) != totalConcurrent {
				t.Fatalf("concurrent rows: captures=%d active=%d pending=%d operations=%d, want %d",
					concurrentHub.count(recordCollectionCaptures), concurrentHub.count(recordCollectionActive),
					concurrentHub.count(recordCollectionPending), concurrentHub.count(recordCollectionOperations), totalConcurrent)
			}
			concurrentActive, err := concurrentService.Active(ctx)
			if err != nil || concurrentActive.Waiting != totalConcurrent || concurrentActive.New != totalConcurrent ||
				concurrentActive.Sensitive != totalConcurrent || concurrentActive.Safe != 0 {
				t.Fatalf("concurrent active = %+v err=%v", concurrentActive, err)
			}
			concurrentBrief, err := concurrentService.Brief(ctx, time.Time{})
			if err != nil || concurrentBrief.Waiting != totalConcurrent {
				t.Fatalf("concurrent brief = %+v err=%v", concurrentBrief, err)
			}
			cov.concurrentChecks++

			cov.check(t)
		})
	}
}
