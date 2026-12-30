package assistant

import "sync"

// live is every assistant process, of any connection, that runs or whose runner is not done with its files yet.
var live sync.Map // *Process -> struct{}

// Lives has p counted among them until it ended or Gone.
func (p *Process) Lives() { live.Store(p, struct{}{}) }

// Gone: this node process has nothing to do with p any more, though it may run on.
func (p *Process) Gone() { live.Delete(p) }

// EachLive looks at them until look says false.
func EachLive(look func(*Process) bool) {
	live.Range(func(k, _ any) bool { return look(k.(*Process)) })
}

// Ref identifies one assistant process generation. Equal refs name the same process across queries; the zero Ref names
// none.
type Ref struct{ p *Process }

func RefTo(p *Process) Ref { return Ref{p} }

// Process is the one r names, nil for the zero Ref.
func (r Ref) Process() *Process { return r.p }

// ExitSignal closes when the process r names exits; nil for the zero Ref.
func (r Ref) ExitSignal() <-chan struct{} {
	if r.p == nil {
		return nil
	}
	return r.p.Exited()
}
