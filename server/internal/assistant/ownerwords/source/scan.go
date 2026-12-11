package source

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	ownerReadPageBytes = 16 << 20
	ownerInspectBytes  = 64 << 20
	ownerRetainBytes   = 16 << 20
)

var errOwnerPageBytes = errors.New("owner_messages: a page exceeds the fleet byte budget")

// UnmarshalJSON refuses a large response before allocating its item tree; the transport still owns the raw frame.
func (p *ownerPage) UnmarshalJSON(raw []byte) error {
	if len(raw) > ownerReadPageBytes {
		return errOwnerPageBytes
	}
	type page ownerPage
	return json.Unmarshal(raw, (*page)(p))
}

// ownerReadState owns one session's progress. Only the coordinator changes it.
type ownerReadState struct {
	target        ownerTarget
	before, pages int
	done          bool
	err           error
}

func ownerScanTargets(ctx context.Context, targets []ownerTarget, from, until time.Time, read ownerReader, offline map[string]string, pages int) *ownerScan {
	return ownerScanBounded(ctx, targets, from, until, read, offline, pages, ownerReaders, ownerInspectBytes, ownerRetainBytes)
}

// ownerScanBounded reads deterministic rounds: one page per active session, with a fleet-wide worker limit.
// Responses are consumed in target order, not completion order, so budgets and equal-time evidence agree with serial reads.
func ownerScanBounded(ctx context.Context, targets []ownerTarget, from, until time.Time, read ownerReader, offline map[string]string, pages, readers, inspect, retain int) *ownerScan {
	ctx, cancel := context.WithTimeout(ctx, ownerReadTimeout)
	defer cancel()
	sc := &ownerScan{}
	for id, name := range offline {
		sc.unread = append(sc.unread, ownerGap{machine: id, text: name + ": offline"})
	}
	states := make([]ownerReadState, 0, len(targets))
	for _, t := range targets {
		if _, off := offline[t.machine]; !off {
			states = append(states, ownerReadState{target: t})
		}
	}
	used := map[string]int{}
	for !sc.limited && ctx.Err() == nil {
		var round []int
		for i := range states {
			s := &states[i]
			if !s.done && s.err == nil && used[s.target.machine] < pages {
				round = append(round, i)
				used[s.target.machine]++
			}
		}
		if len(round) == 0 {
			break
		}
		for start := 0; start < len(round) && !sc.limited && ctx.Err() == nil; start += readers {
			batch := round[start:min(start+readers, len(round))]
			results := make([]ownerPage, len(batch))
			errs := make([]error, len(batch))
			var wg sync.WaitGroup
			for j, i := range batch {
				wg.Go(func() {
					s := &states[i]
					results[j], errs[j] = read(ctx, s.target.machine, s.target.session, s.before)
				})
			}
			wg.Wait()
			for j, i := range batch {
				s := &states[i]
				if sc.limited {
					break
				}
				if errs[j] != nil {
					if errors.Is(errs[j], errOwnerPageBytes) {
						sc.limited = true
						break
					}
					if ctx.Err() == nil {
						s.err = errs[j]
					}
					continue
				}
				n := ownerSize(results[j], inspect)
				if n > inspect {
					sc.limited = true
					break
				}
				inspect -= n
				s.pages++
				s.consume(sc, results[j], from, until, &retain)
				results[j] = ownerPage{}
				if inspect == 0 {
					sc.limited = true
				}
			}
		}
	}
	sc.readGaps(states)
	sortGaps(sc.unread)
	sortGaps(sc.incomplete)
	sc.evidence.compact(sc.lines)
	return sc
}

func (s *ownerReadState) consume(sc *ownerScan, page ownerPage, from, until time.Time, retain *int) {
	t := s.target
	typed := map[int]bool{}
	for _, pos := range transcript.UserInputPositions(page.Items) {
		typed[pos.Seq] = true
	}
	first, reached := 0, false
	for _, it := range page.Items {
		if first == 0 || it.Seq < first {
			first = it.Seq
		}
		if it.TS.IsZero() {
			continue
		}
		if it.TS.Before(from.Add(-ownerLookback)) {
			reached = true
			continue
		}
		if !it.TS.Before(until) {
			continue
		}
		var calls ownerEvidence
		var lines []ownerScanned
		if it.Kind == proto.KindToolUse {
			calls.add(it, t.machine, t.session, t.machineName+" / "+t.title)
		} else if it.Role == "user" && !it.TS.Before(from) {
			line := ownerLine{item: it, machine: t.machine, session: t.session, pane: t.pane, persona: t.persona, typedTurn: typed[it.Seq]}
			if !judgeOwnerLine(line).skip {
				// Keep only fields read by judgeOwnerLine and the row/cursor, never images, tool results or views.
				line.item = proto.Item{ID: it.ID, Seq: it.Seq, TS: it.TS, Role: it.Role, Kind: it.Kind, Text: it.Text,
					ClientMsgID: it.ClientMsgID, From: it.From, Injected: it.Injected, Source: it.Source}
				lines = append(lines, ownerScanned{line: line, target: &t})
			}
		}
		if len(lines) == 0 && len(calls.calls) == 0 {
			continue
		}
		// Charge spare slice capacity as well; this deliberately overcounts shared target strings.
		n := 2*ownerSize(lines, *retain) + 2*ownerSize(calls.calls, *retain)
		if n > *retain {
			sc.limited = true
			return
		}
		*retain -= n
		sc.lines = append(sc.lines, lines...)
		sc.evidence.calls = append(sc.evidence.calls, calls.calls...)
	}
	s.done = reached || !page.HasMore || len(page.Items) == 0 || first <= 1 || (s.before > 0 && first >= s.before)
	s.before = first
}

func (sc *ownerScan) readGaps(states []ownerReadState) {
	type counts struct {
		total, failed, skipped int
		name                   string
	}
	machines := map[string]counts{}
	for _, s := range states {
		t := s.target
		c := machines[t.machine]
		c.total++
		c.name = t.machineName
		where := t.machineName + " / " + t.title + " (" + t.session + "): "
		why := ""
		switch {
		case s.err != nil:
			why = s.err.Error()
			if s.pages == 0 {
				c.failed++
			}
		case !s.done:
			if s.pages == 0 {
				c.skipped++
				why = "not read (the read's time or page budget ran out first)"
			} else {
				why = "not read back to the window's start (the read's time or page budget ran out)"
			}
			if sc.limited {
				why += "; the fleet byte budget ran out"
			}
		}
		if why != "" {
			gap := ownerGap{machine: t.machine, text: where + why}
			if s.pages == 0 {
				sc.unread = append(sc.unread, gap)
			} else {
				sc.incomplete = append(sc.incomplete, gap)
			}
		}
		machines[t.machine] = c
	}
	for m, c := range machines {
		if c.failed+c.skipped != c.total {
			continue
		}
		kept := sc.unread[:0]
		for _, gap := range sc.unread {
			if gap.machine != m {
				kept = append(kept, gap)
			}
		}
		sc.unread = kept
		why := "no session could be read"
		if c.skipped == 0 {
			why = "every read failed"
		} else if c.failed == 0 {
			why = "not read (the read's time or page budget ran out first)"
		}
		if sc.limited && c.skipped > 0 {
			why += "; the fleet byte budget ran out"
		}
		sc.unread = append(sc.unread, ownerGap{machine: m, text: c.name + ": " + why})
	}
}

// ownerSize conservatively counts backing storage, including fields omitted from JSON, without marshaling another copy.
// Time's location is shared clock metadata, not scan-owned data. Stop counting as soon as the caller's limit is exceeded.
func ownerSize(value any, limit int) int {
	var size func(reflect.Value) int
	size = func(v reflect.Value) int {
		if !v.IsValid() {
			return 0
		}
		n := int(v.Type().Size())
		if v.Type() == reflect.TypeFor[time.Time]() {
			return n
		}
		switch v.Kind() {
		case reflect.String:
			n += v.Len()
		case reflect.Pointer, reflect.Interface:
			if !v.IsNil() {
				n += size(v.Elem())
			}
		case reflect.Slice:
			n += (v.Cap() - v.Len()) * int(v.Type().Elem().Size())
			fallthrough
		case reflect.Array:
			for i := 0; i < v.Len() && n <= limit; i++ {
				n += size(v.Index(i))
			}
		case reflect.Struct:
			for i := 0; i < v.NumField() && n <= limit; i++ {
				n += size(v.Field(i))
			}
		case reflect.Map:
			it := v.MapRange()
			for n <= limit && it.Next() {
				n += 32 + size(it.Key()) + size(it.Value())
			}
		}
		return n
	}
	return size(reflect.ValueOf(value))
}

// compact keeps only the latest call that proves each candidate line. Matching words are no longer needed afterwards.
func (e *ownerEvidence) compact(lines []ownerScanned) {
	e.sort()
	proofs := make(map[string]ownerCall)
	for _, l := range lines {
		v := judgeOwnerLine(l.line)
		if v.source != ownerSourceTyped && v.source != ownerSourceRoute {
			continue
		}
		if c, ok := e.sender(v.words, l.line.item.TS, l.line.machine, l.line.session); ok {
			c.words = ""
			proofs[ownerLineID(l.line)] = c
		}
	}
	e.calls, e.proofs = nil, proofs
}

// sort orders equal-time calls by their identity too, never by which reader finished first.
func ownerCallLess(a, b ownerCall) bool {
	if !a.at.Equal(b.at) {
		return a.at.Before(b.at)
	}
	for _, pair := range [][2]string{{a.machine, b.machine}, {a.session, b.session}, {a.name, b.name}, {a.who, b.who}, {a.words, b.words}} {
		if pair[0] != pair[1] {
			return pair[0] < pair[1]
		}
	}
	return false
}

func (e *ownerEvidence) proof(words string, l ownerLine) (ownerCall, bool) {
	if e.proofs != nil {
		c, ok := e.proofs[ownerLineID(l)]
		return c, ok
	}
	return e.sender(words, l.item.TS, l.machine, l.session)
}
