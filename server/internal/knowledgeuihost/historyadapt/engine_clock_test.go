package historyadapt

import (
	"testing"
	"time"
)

// Keep real RPC, authorization and publication. The connector,
// the clock and machine load are synthetic.
func (p *pair) accelerate(t *testing.T) {
	t.Helper()
	if _, err := p.observe(t, &controls{host: p.h, instance: "fixture"}, nil); err != nil {
		t.Fatal(err, p.ops)
	}
}

// The observer runs after the production operation, including its local write.
func (p *pair) observe(t *testing.T, ctl *controls, after func(*session, engineOp, any) bool) (int, error) {
	t.Helper()
	prog := &smokeProgram{pairProgram: runProgram(t)}
	r := &session{ctx: t.Context(), ctl: ctl, now: p.h.now, assets: p.h.assets, slot: prog, closed: func() { t.Fatal("unable to save stop") }}
	defer r.close()
	if err := r.open(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	var answer any
	for range 250000 {
		op, err := r.next(answer)
		if err != nil {
			return prog.peak, err
		}
		p.ops[op.Op]++
		switch op.Op {
		case "done":
			if len(op.Args) > 0 {
				return prog.peak, errStep
			}
			t.Logf("reads=%d, searches=%d, exchanges=%d peak=%d bytes=%d bytes/page=%d elapsed/page=%s IPC=%s", p.h.pages, p.h.searched, prog.calls, prog.peak, prog.bytes, prog.bytes/max(1, p.h.pages), time.Since(started)/time.Duration(max(1, p.h.pages)), prog.ipc)
			if prog.peak > frameLimit {
				t.Fatal("oversized exchange")
			}
			return prog.peak, nil
		case "pressure":
			answer = r.pressure()
			if after != nil && after(r, op, answer) {
				return prog.peak, nil
			}
			answer = pressureSnapshot{}
			continue
		case "wait":
			var dur time.Duration
			if unpack(op.Args, &dur) != nil || dur < 0 || dur > 30*time.Second {
				t.Fatal("invalid delay")
			}
			p.now = p.now.Add(dur)
			answer = struct{}{}
		default:
			answer, err = r.answer(op)
			if err != nil {
				return prog.peak, err
			}
		}
		if after != nil && after(r, op, answer) {
			return prog.peak, nil
		}
	}
	panic("unbounded history round")
}
