package historyadapt

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"pgregory.net/rapid"
)

func TestStepDecodingRejectsInventedFields(t *testing.T) {
	for _, tail := range []string{`"cursor":"x"`, `"written":999`, `"direction":"before"`, `"position":0`, `"end":true`, `"edge":12`, `"approved_at":"2026-01-01T00:00:00Z"`, `"cover":[0,1],"finish":false`, `"cover":[0,1,2]`, `"cover":[null,1]`, `"limit":0`, `"op":"commit"`, `"finish":null`, `"page":"b"`} {
		raw := fmt.Sprintf(`{"version":1,"round":"r","op":"commit","page":"p",%s}`, tail)
		if _, err := decodeStep([]byte(raw), "r"); err == nil {
			t.Errorf("accepted %s", tail)
		}
	}
	for _, raw := range []string{`{"version":1,"round":"r","op":"finish","chat":"c","page":"p"}`, `{"version":1,"round":"other","op":"done"}`, `{"version":2,"round":"r","op":"done"}`, `{"version":1,"round":"r","op":"done"}{}`} {
		if _, err := decodeStep([]byte(raw), "r"); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestStepPageProof(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 40).Draw(rt, "length")
		at := time.Unix(100, 0)
		c := &boundChat{view: stepChat{Plan: history.ReadPlan{Read: true, Whole: true}, Cutoff: at}}
		p := &issuedPage{chat: c, view: stepPage{Ref: "p", Op: "read", More: true, Next: "boundary"}, older: "opaque"}
		req := stepResponse{Version: 1, Round: "r", Op: "commit", Page: "p"}
		for i := range n {
			k := fmt.Sprint(i)
			p.view.Messages = append(p.view.Messages, stepMessage{Ref: k, At: at})
			p.body = append(p.body, history.SourceMessage{At: at, ID: k, Text: "saved"})
			req.Keep = append(req.Keep, k)
		}
		raw, _ := json.Marshal(req)
		op, err := decodeStep(raw, "r")
		if err != nil {
			rt.Fatal(err)
		}
		v, err := p.prove(op)
		if err != nil || len(v.Messages) != n || v.Next.Cursor != "opaque" || v.Next.Read != n {
			rt.Fatalf("authentic page refused: %v", err)
		}
		i := rapid.IntRange(0, n-1).Draw(rt, "row")
		switch rapid.IntRange(0, 6).Draw(rt, "attack") {
		case 0:
			req.Keep[i] = "foreign"
		case 1:
			req.Keep = append(req.Keep, req.Keep[i])
		case 2:
			req.Keep = req.Keep[:n-1]
		case 3:
			req.Drop = req.Keep[i : i+1]
			req.Keep = append(req.Keep[:i], req.Keep[i+1:]...)
		case 4:
			req.Finish = true
		case 5:
			req.Page = "other"
		case 6:
			req.Cover = &[2]int64{0, 100}
		}
		if _, err = p.prove(req); err == nil {
			rt.Fatal("forged commit accepted")
		}
	})
}

func TestStepPositionProof(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		lo := rapid.Int64Range(1, 100).Draw(rt, "start")
		n := rapid.IntRange(3, 30).Draw(rt, "count")
		gap := rapid.IntRange(1, n-2).Draw(rt, "gap")
		hi := lo + int64(n) - 1
		at := time.Unix(100, 0)
		c := &boundChat{view: stepChat{Plan: history.ReadPlan{Read: true, Personal: true, Mine: true, Context: n}, Cutoff: at, Positions: positionsOf(&history.PositionState{Anchors: []history.PositionAnchor{{Pos: lo, Mine: true, At: at}}})}}
		p := &issuedPage{chat: c, view: stepPage{Ref: "p", Op: "read", Direction: "around", Position: &lo}}
		op := stepResponse{Page: "p", Cover: &[2]int64{lo, hi}}
		for i := range n {
			if i == gap {
				continue
			}
			pos := lo + int64(i)
			ref := fmt.Sprint(pos)
			p.view.Messages = append(p.view.Messages, stepMessage{Ref: ref, At: at, Position: &pos, Mine: i == 0})
			p.body = append(p.body, history.SourceMessage{Position: ref, At: at, Mine: i == 0})
			if i == 0 {
				op.Keep = []string{ref}
			} else {
				op.Context = append(op.Context, ref)
			}
		}
		if _, err := p.prove(op); err != nil {
			rt.Fatal(err)
		}
		op.Finish = true
		if _, err := p.prove(op); err == nil {
			rt.Fatal("positional page used the backward finish flag")
		}
		op.Finish = false
		for _, extra := range [][2]int64{{lo - 1, hi}, {lo, hi + 1}} {
			op.Cover = &extra
			if _, err := p.prove(op); err == nil {
				rt.Fatal("around page credited an unobserved edge", extra)
			}
		}
	})
}

func TestStepContextProof(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		width := rapid.IntRange(0, 9).Draw(rt, "context")
		distance := rapid.IntRange(1, 10).Draw(rt, "distance")
		mention := rapid.Bool().Draw(rt, "mention")
		bot := rapid.Bool().Draw(rt, "bot")
		ignore := rapid.Bool().Draw(rt, "exclude bots")
		plan := history.ReadPlan{Read: true, Personal: true, Mine: !mention, Mentions: mention, IgnoreBotSenders: ignore}
		if mention {
			plan.MentionContext = width
		} else {
			plan.Context = width
		}
		start := time.Unix(123, 0)
		c := &boundChat{view: stepChat{Plan: plan, Cutoff: start}, rules: history.KBHistoryAnchors{
			Mention: func(m history.SourceMessage) bool { return m.Mentioned && !(ignore && m.SenderType == "bot") },
		}}
		p := issuedPage{chat: c, view: stepPage{Op: "read", Ref: "page"}}
		op := stepResponse{Page: "page", Finish: true}
		active := !mention || !bot || !ignore
		for i := 0; i <= distance; i++ {
			body := history.SourceMessage{ID: fmt.Sprint(i), At: start.Add(time.Duration(i) * time.Minute), Mentioned: i == 0 && mention, Mine: i == 0 && !mention}
			if bot {
				body.SenderType = "bot"
			}
			fact := c.message(body)
			p.view.Messages = append(p.view.Messages, fact)
			p.body = append(p.body, body)
			switch {
			case active && i == 0:
				op.Keep = append(op.Keep, fact.Ref)
			case active && i <= width:
				op.Context = append(op.Context, fact.Ref)
			default:
				op.Drop = append(op.Drop, fact.Ref)
			}
		}
		if _, err := p.prove(op); err != nil {
			rt.Fatal("valid context refused", err)
		}
		last := p.view.Messages[distance].Ref
		if active && distance <= width {
			op.Context = op.Context[:len(op.Context)-1]
			op.Drop = append(op.Drop, last)
		} else {
			op.Drop = op.Drop[:len(op.Drop)-1]
			op.Context = append(op.Context, last)
		}
		if _, err := p.prove(op); err == nil {
			rt.Fatal("context crossed authorization")
		}
	})
}

func TestStepCertifiedDeletion(t *testing.T) {
	at := time.Unix(777, 0)
	c := &boundChat{view: stepChat{Plan: history.ReadPlan{Read: true, Personal: true, Mine: true, Context: 1}, Cutoff: at, Positions: positionsOf(&history.PositionState{Anchors: []history.PositionAnchor{{Pos: 5, Mine: true, At: at}}})}}

	lo, hi := int64(4), int64(6)
	p := issuedPage{chat: c, view: stepPage{Direction: "around", Position: new(int64(5)), Op: "read", Ref: "p", Deferred: true, Reason: "history_around_incomplete", ProvenLo: &lo, ProvenHi: &hi}}
	op := stepResponse{Page: "p", Cover: &[2]int64{4, 6}}
	if _, err := p.prove(op); err != nil {
		t.Fatal(err)
	}
	hi--
	if _, err := p.prove(op); err == nil {
		t.Fatal("claimed a wider deletion than the source certified")
	}
}

func TestStepCrossPageBuffer(t *testing.T) {
	at := time.Unix(100, 0)
	c := &boundChat{view: stepChat{Plan: history.ReadPlan{Read: true, Personal: true, Mine: true, Context: 1}, Cutoff: at}}
	p := issuedPage{chat: c, older: "opaque", body: []history.SourceMessage{{ID: "one", At: at.Add(time.Minute)}}, view: stepPage{Ref: "p", More: true, Messages: []stepMessage{{Ref: "r", At: at.Add(time.Minute)}}}}
	if _, err := p.prove(stepResponse{Page: "p", Drop: []string{"r"}}); err == nil {
		t.Fatal("discarded unresolved edge")
	}
	page, err := p.prove(stepResponse{Page: "p", Buffer: []string{"r"}})
	if err != nil {
		t.Fatal(err)
	}
	c.previous = page.Next
	c.view.Ring = p.view.Messages
	p = issuedPage{chat: c, body: []history.SourceMessage{{ID: "two", Mine: true, At: at}}, view: stepPage{Ref: "next", Messages: []stepMessage{{Ref: "m", At: at, Mine: true}}}}
	page, err = p.prove(stepResponse{Page: "next", Keep: []string{"m"}, Context: []string{"r"}, Finish: true})
	if err != nil || len(page.Messages) != 2 || len(page.Next.Filter.Ring) != 0 || page.Next.Read != 2 {
		t.Fatal("lost cross-page context", err)
	}
}

// A narrower owner window can be known before the gap on its newer side.
// Once the wider mention span has passed, the window must be emitted even
// if the older edge is still open.
func TestStepBufferedGap(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		span := rapid.IntRange(0, 6).Draw(rt, "owner width")
		width := span + rapid.IntRange(1, 6).Draw(rt, "extra mention width")
		end := width + rapid.IntRange(1, 10).Draw(rt, "dropped")
		plan := history.ReadPlan{Read: true, Personal: true, Mine: true, Mentions: true, Context: span, MentionContext: width}
		c := &boundChat{view: stepChat{Plan: plan}}
		at := func(i int) time.Time { return time.Unix(int64(100+i), 0) }
		var written []history.SourceMessage
		for _, bounds := range [][2]int{{0, end}, {-width, 0}} {
			lo, hi := bounds[0], bounds[1]
			p := issuedPage{chat: c, older: fmt.Sprint(lo), view: stepPage{Ref: "p", More: true}}
			op := stepResponse{Page: "p"}
			for i := lo; i < hi; i++ {
				id := fmt.Sprint(i)
				p.body = append(p.body, history.SourceMessage{ID: id, At: at(i), Mine: i == 0})
				p.view.Messages = append(p.view.Messages, stepMessage{Ref: id, At: at(i), Mine: i == 0})
			}
			for _, m := range append(p.view.Messages, c.view.Ring...) {
				switch {
				case m.Mine:
					op.Keep = append(op.Keep, m.Ref)
				case !m.At.Before(at(-span)) && !m.At.After(at(span)):
					op.Context = append(op.Context, m.Ref)
				case m.At.Before(at(lo + width)):
					op.Buffer = append(op.Buffer, m.Ref)
				default:
					op.Drop = append(op.Drop, m.Ref)
				}
			}
			page, err := p.prove(op)
			if err != nil {
				rt.Fatal(err)
			}
			if lo == 0 && (len(page.Messages) == 0) != (width > span+1) {
				rt.Fatal("hold the window only while a newer row is unresolved")
			}
			written = append(page.Messages, written...)
			f := page.Next.Filter
			if len(f.Ring) > width || f.Read != end-lo {
				rt.Fatal("unbounded buffer or counted a row twice", f)
			}
			c.previous, c.view.Older, c.view.Ring = page.Next, f.Older, nil
			for _, m := range f.Ring {
				c.view.Ring = append(c.view.Ring, stepMessage{Ref: m.ID, At: m.At, Mine: m.Mine})
			}
		}
		if len(written) != 2*span+2 {
			rt.Fatal("expected the owner window and one closed gap", len(written))
		}
		for i, m := range written[:2*span+1] {
			if m.ID != fmt.Sprint(i-span) {
				rt.Fatal("wrong message", m.ID)
			}
		}
		line := written[len(written)-1]
		want := history.OmissionLine(at(span+1), end-span-1)
		if line.Text != want.Text || !line.At.Equal(want.At) {
			rt.Fatal("wrong gap", line.Text, line.At, want.Text, want.At)
		}
	})
}
