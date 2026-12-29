package handovertest

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/sessionhost"
)

type StdioHost struct{ entries []sessionhost.Hosted }

func (h StdioHost) Kind() sessionhost.Kind { return sessionhost.KindStdio }

func (h StdioHost) Launch(context.Context, sessionhost.LaunchSpec) (sessionhost.Ref, error) {
	return sessionhost.Ref{}, errors.New("not here")
}

func (h StdioHost) List(context.Context) ([]sessionhost.Hosted, error) {
	return slices.Clone(h.entries), nil
}

func (h StdioHost) Attach(context.Context, sessionhost.Ref, sessionhost.Cursor) (sessionhost.Stream, error) {
	return ptyTestNopStream{}, nil
}

func (h StdioHost) Detach(sessionhost.Ref) (sessionhost.Cursor, error) {
	return sessionhost.Cursor{}, nil
}

func (h StdioHost) Probe(context.Context, sessionhost.Ref) (sessionhost.Health, error) {
	return sessionhost.Health{Alive: true}, nil
}

func (h StdioHost) Release(context.Context, sessionhost.Ref, string) error { return nil }

type ptyTestNopStream struct{}

func (ptyTestNopStream) Next(ctx context.Context) (sessionhost.Frame, error) {
	<-ctx.Done()
	return sessionhost.Frame{}, ctx.Err()
}

func (ptyTestNopStream) Write(context.Context, sessionhost.Input) error { return nil }

func (ptyTestNopStream) Close() error { return nil }

type Spawner struct{}

func (Spawner) Spawn(context.Context, sessionhost.Snapshot) error { return nil }

func (Spawner) Rollback(context.Context, sessionhost.Snapshot, sessionhost.Report) error {
	return nil
}

type Locker struct{}

func (Locker) Freeze(context.Context) error { return nil }

func (Locker) Thaw() {}
