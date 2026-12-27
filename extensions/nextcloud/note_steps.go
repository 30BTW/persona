package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type noteStep struct {
	Review string `json:"review"`
	Part   int    `json:"part"`
}

func parseNoteStep(raw json.RawMessage) (noteStep, error) {
	var step noteStep
	if decodeStrictObject(raw, 512, &step, "review", "part") != nil || len(step.Review) != 32 || strings.ToLower(step.Review) != step.Review ||
		step.Part < 1 || step.Part > maxNoteParts {
		return noteStep{}, errors.New("use the exact review and part from the prepared note")
	}
	if _, err := hex.DecodeString(step.Review); err != nil {
		return noteStep{}, errors.New("invalid Nextcloud note review")
	}
	return step, nil
}

func (s noteStep) key(cl *client) string {
	encoded, _ := json.Marshal([]any{"note-review-v1", cl.base, cl.username, s})
	sum := sha256.Sum256(encoded)
	return reviewedNoteAction + ":sha256:" + hex.EncodeToString(sum[:])
}

func (a *app) draftLocked(cl *client, id string) *noteDraft {
	a.pruneNotesLocked(a.noteTime())
	for _, d := range a.noteDrafts {
		if d.plan.Review == id && d.generation == cl && a.client == cl {
			return d
		}
	}
	return nil
}

func (a *app) describeConnectorNote(name string, raw json.RawMessage) (actionDescription, error) {
	cl, _, _ := a.snapshot()
	if cl == nil {
		return actionDescription{}, errors.New("Nextcloud is not configured")
	}
	labels := textsFor(cl.locale)
	if name != reviewedNoteAction {
		card, err := describeAction(name, raw)
		if errors.Is(err, errFullReview) {
			return actionDescription{}, errors.New(labels.noteLong)
		}
		return card, err
	}
	step, err := parseNoteStep(raw)
	if err != nil {
		return actionDescription{}, errors.New(labels.noteOrder)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.draftLocked(cl, step.Review)
	if d == nil {
		return actionDescription{}, errors.New(labels.noteExpired)
	}
	return d.describe(step.Part)
}

// Only connector confirmations are serialized. Do not hold the app lock
// across network I/O or wait for another operation after cancellation.
func (a *app) noteSlot(ctx context.Context) (func(), error) {
	a.mu.Lock()
	if a.noteGate == nil {
		a.noteGate = make(chan struct{}, 1)
	}
	gate := a.noteGate
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	}
}

// Earlier versions could commit a large note in one call. A completed
// receipt still replays after upgrade. Fresh writes always need every
// character to fit the card or an ordered approval for each part.
func (a *app) commitConnectorNote(ctx context.Context, id, name string, raw json.RawMessage) (actionResult, error) {
	var none actionResult
	if err := validRequestID(id); err != nil {
		return none, err
	}
	cl, hub, store := a.snapshot()
	if cl == nil || store == nil {
		return none, errors.New("Nextcloud is not configured")
	}
	labels := textsFor(cl.locale)
	var in createArgs
	var step noteStep
	var key, legacy string
	var err error
	switch name {
	case "nextcloud_create_note":
		in, err = parseNote(raw)
		if err != nil {
			return none, err
		}
		key, legacy, err = hashNoteReceiptKey(name, in)
		if err != nil {
			return none, err
		}
	case reviewedNoteAction:
		step, err = parseNoteStep(raw)
		if err != nil {
			return none, errors.New(labels.noteOrder)
		}
		key = step.key(cl)
	default:
		return none, fmt.Errorf("unknown action %q", name)
	}
	release, err := a.noteSlot(ctx)
	if err != nil {
		return none, err
	}
	defer release()
	if ctx.Err() != nil {
		return none, ctx.Err()
	}
	if current, _, _ := a.snapshot(); current != cl {
		return none, errors.New(labels.noteExpired)
	}
	if text, done, flight, err := store.lookup(id, key, legacy); err != nil || done {
		return actionResult{Text: text}, err
	} else if flight != nil {
		result, _, err := store.waitInFlight(ctx, flight)
		return actionResult{Text: result}, err
	}
	prepared, progress, err := a.takeStep(ctx, cl, id, in, step)
	if err != nil || progress != "" {
		return actionResult{Text: progress}, err
	}
	return a.saveConfirmedNote(ctx, id, cl, hub, store, prepared, key, legacy)
}

// takeStep either records a local part, replays that step or hands a
// single complete immutable draft to the existing conditional writer.
// A final claim consumes the temporary ticket before the network call.
func (a *app) takeStep(ctx context.Context, cl *client, id string, direct createArgs, step noteStep) (createArgs, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var none createArgs
	labels := textsFor(cl.locale)
	if ctx.Err() != nil {
		return none, "", ctx.Err()
	}
	if a.client != cl {
		return none, "", errors.New(labels.noteExpired)
	}
	a.pruneNotesLocked(a.noteTime())
	for _, d := range a.noteDrafts {
		if receipt, ok := d.receipts[id]; ok {
			if d.plan.Review != step.Review || receipt.part != step.Part {
				return none, "", errors.New(labels.noteOrder)
			}
			return none, receipt.text, nil
		}
	}
	if step.Review == "" {
		if !singleCard(direct) {
			return none, "", errors.New(labels.noteLong)
		}
		return direct, "", nil
	}
	d := a.draftLocked(cl, step.Review)
	if d == nil {
		return none, "", errors.New(labels.noteExpired)
	}
	if _, err := d.describe(step.Part); err != nil {
		return none, "", err
	}
	if step.Part == d.plan.Parts {
		in := d.request
		a.dropNoteLocked(d.plan.Review)
		return in, "", nil
	}
	progress := noteReviewProgress{Review: step.Review, Next: step.Part + 1, Parts: d.plan.Parts, Message: labels.noteNext}
	data, err := json.Marshal(progress)
	if err != nil {
		return none, "", err
	}
	d.plan.Next = progress.Next
	d.receipts[id] = notePartReceipt{part: step.Part, text: string(data)}
	return none, string(data), nil
}
