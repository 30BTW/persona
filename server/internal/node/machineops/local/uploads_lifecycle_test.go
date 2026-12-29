package local

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type lcFixture struct {
	u    *Uploads
	home string
}

func newLifecycleFixture(t *testing.T) *lcFixture {
	t.Helper()
	return &lcFixture{u: NewUploads(testUploadFS{}), home: t.TempDir()}
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

func (f *lcFixture) begin(t *testing.T, p map[string]any) string {
	t.Helper()
	name := asString(p["name"])
	size := asInt64(p["size"])
	dest := asString(p["dest"])
	conflict := asString(p["conflict"])
	dir, limit, random, into := f.home, proto.MaxUploadBytes, false, false
	switch dest {
	case proto.UploadDestTerminal:
		dir = filepath.Join(f.home, "uploads", "terminal", time.Now().Format("2006-01-02"))
		limit, random = proto.MaxTerminalUploadBytes, true
	case proto.UploadDestHealth:
		dir = filepath.Join(f.home, "health")
	case proto.UploadDestDir:
		dir = asString(p["dir"])
		limit = proto.MaxDirUploadBytes
		into = true
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	id, err := f.u.BeginIn(dir, name, size, int64(limit), random)
	if err != nil {
		t.Fatal(err)
	}
	if into {
		f.u.Configure(id, true, dir, conflict, false, nil, false)
	}
	return id
}

func (f *lcFixture) call(t *testing.T, method string, p map[string]any, out *proto.UploadedFile) error {
	t.Helper()
	id := asString(p["upload_id"])
	switch method {
	case "chunk":
		data, _ := p["data"].([]byte)
		_, err := f.u.Chunk(id, asInt64(p["offset"]), data)
		return err
	case "end":
		file, err := f.u.EndFile(id, time.Now())
		if err == nil && out != nil {
			*out = file
		}
		return err
	case "abort":
		f.u.Abort(id)
		return nil
	}
	t.Fatalf("unknown method %s", method)
	return nil
}

func TestUploadAbortDuringChunk(t *testing.T) {
	f := newLifecycleFixture(t)
	data := bytes.Repeat([]byte("x"), proto.UploadChunkBytes)
	id := f.begin(t, map[string]any{"name": "cancelled.txt", "size": len(data)})
	gate, part := gateUpload(t, f.u, id, false)
	done := make(chan error, 1)
	go func() { _, e := f.u.Chunk(id, 0, data); done <- e }()
	<-gate.entered
	if f.u.lookup(id) == nil {
		t.Error("busy upload is invisible to cancellation")
	}
	for i := 0; i < 2; i++ {
		if err := f.call(t, "abort", map[string]any{"upload_id": id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, method := range []string{"chunk", "end", "chunk", "end"} {
		if err := f.call(t, method, map[string]any{"upload_id": id, "data": []byte("x")}, nil); err == nil {
			t.Errorf("concurrent %s succeeded", method)
		}
	}
	if gate.closes.Load() != 0 {
		t.Error("abort closed a file still owned by a write")
	}
	if _, err := os.Stat(part); err != nil {
		t.Fatalf("part removed before writer settled: %v", err)
	}

	other := f.begin(t, map[string]any{"name": "independent.txt", "size": 0})
	var out proto.UploadedFile
	if err := f.call(t, "end", map[string]any{"upload_id": other}, &out); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	if err := awaitUpload(t, done); err == nil {
		t.Error("canceled chunk reported success")
	}
	assertRetired(t, f.u, id, part)
	if gate.closes.Load() != 1 {
		t.Errorf("closed canceled part %d times", gate.closes.Load())
	}
	retry := f.begin(t, map[string]any{"name": "cancelled.txt", "size": 0})
	if err := f.call(t, "end", map[string]any{"upload_id": retry}, nil); err != nil {
		t.Fatalf("new upload after abort: %v", err)
	}
}

func TestUploadAbortBeforePublication(t *testing.T) {
	for _, tc := range []struct {
		dest, conflict string
	}{
		{}, {dest: proto.UploadDestTerminal}, {dest: proto.UploadDestHealth},
		{dest: proto.UploadDestDir}, {dest: proto.UploadDestDir, conflict: proto.UploadConflictKeep},
		{dest: proto.UploadDestDir, conflict: proto.UploadConflictReplace},
	} {
		t.Run("dest="+tc.dest+"/conflict="+tc.conflict, func(t *testing.T) {
			f := newLifecycleFixture(t)
			p := map[string]any{"name": "cancelled.txt", "size": 0, "dest": tc.dest, "conflict": tc.conflict}
			var existing string
			if tc.dest == proto.UploadDestDir {
				p["dir"] = f.home
			}
			if tc.conflict != "" {
				existing = filepath.Join(f.home, "cancelled.txt")
				if err := os.WriteFile(existing, []byte("original"), 0o640); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(existing, 0o640); err != nil {
					t.Fatal(err)
				}
			}
			id := f.begin(t, p)
			gate, part := gateUpload(t, f.u, id, true)
			done := make(chan error, 1)
			go func() { done <- f.call(t, "end", map[string]any{"upload_id": id}, nil) }()
			<-gate.entered
			if err := f.call(t, "abort", map[string]any{"upload_id": id}, nil); err != nil {
				t.Fatal(err)
			}
			close(gate.release)
			if err := awaitUpload(t, done); err == nil {
				t.Error("finalization published after abort won")
			}
			assertRetired(t, f.u, id, part)
			if gate.closes.Load() != 1 {
				t.Errorf("closed canceled part %d times", gate.closes.Load())
			}
			entries, err := os.ReadDir(filepath.Dir(part))
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if existing != "" {
				want = 1
				if b, err := os.ReadFile(existing); err != nil || string(b) != "original" {
					t.Errorf("existing destination changed: %q %v", b, err)
				}
				if st, err := os.Stat(existing); err != nil {
					t.Errorf("existing destination: %v", err)
				} else if st.Mode().Perm() != 0o640 {
					t.Errorf("existing permissions changed: %04o, want 0640", st.Mode().Perm())
				}
			}
			if len(entries) != want {
				t.Errorf("publication left files: %v, want %d", entries, want)
			}
		})
	}
}

func TestUploadAbortAfterPublication(t *testing.T) {
	f := newLifecycleFixture(t)
	id := f.begin(t, map[string]any{"name": "committed.txt", "size": 0})
	up := f.u.lookup(id)
	up.mu.Lock()
	epoch := up.epoch
	up.mu.Unlock()
	var out proto.UploadedFile
	if err := f.call(t, "end", map[string]any{"upload_id": id}, &out); err != nil {
		t.Fatal(err)
	}
	if err := f.call(t, "abort", map[string]any{"upload_id": id}, nil); err != nil {
		t.Fatal(err)
	}
	f.u.expire(id, up, epoch)
	up.mu.Lock()
	timer := up.idle
	up.mu.Unlock()
	if timer != nil {
		t.Error("committed upload retained a timer")
	}
	if st, err := os.Stat(out.Path); err != nil || st.Size() != 0 {
		t.Fatalf("committed upload was undone: %v", err)
	}
	if err := f.call(t, "end", map[string]any{"upload_id": id}, nil); err == nil {
		t.Fatal("committed upload ended twice")
	}
}

func TestUploadStaleExpiry(t *testing.T) {
	f := newLifecycleFixture(t)
	id := f.begin(t, map[string]any{"name": "expires.txt", "size": 1})
	up := f.u.lookup(id)
	up.mu.Lock()
	stale := up.epoch
	up.mu.Unlock()
	gate, part := gateUpload(t, f.u, id, false)
	done := make(chan error, 1)
	go func() { _, e := f.u.Chunk(id, 0, []byte("x")); done <- e }()
	<-gate.entered
	f.u.expire(id, up, stale)
	up.mu.Lock()
	retired, timer := up.retired, up.idle
	up.mu.Unlock()
	if retired || timer != nil {
		t.Error("stale callback canceled fresh work or active work retained an idle timer")
	}
	close(gate.release)
	if err := awaitUpload(t, done); err != nil {
		t.Fatalf("fresh write failed after a stale expiry: %v", err)
	}
	f.u.expire(id, up, stale)
	if f.u.lookup(id) != up {
		t.Fatal("stale callback retired the refreshed upload")
	}
	up.mu.Lock()
	current := up.epoch
	up.mu.Unlock()
	f.u.expire(id, up, current)
	f.u.expire(id, up, current)
	assertRetired(t, f.u, id, part)
	up.mu.Lock()
	timer = up.idle
	up.mu.Unlock()
	if timer != nil {
		t.Error("retired upload retained an idle timer")
	}
}

func TestUploadConcurrentEnd(t *testing.T) {
	f := newLifecycleFixture(t)
	id := f.begin(t, map[string]any{"name": "once.txt", "size": 0})
	gate, _ := gateUpload(t, f.u, id, true)
	done := make(chan error, 1)
	var out proto.UploadedFile
	go func() { done <- f.call(t, "end", map[string]any{"upload_id": id}, &out) }()
	<-gate.entered
	for _, method := range []string{"end", "chunk", "end"} {
		if err := f.call(t, method, map[string]any{"upload_id": id}, nil); err == nil {
			t.Errorf("concurrent %s succeeded", method)
		}
	}
	close(gate.release)
	if err := awaitUpload(t, done); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(out.Path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one publication: %v %v", entries, err)
	}
}

type failingUploadFile struct {
	UploadFile
	short              bool
	writeErr, closeErr error
	closes             atomic.Int32
}

func (f *failingUploadFile) Write(p []byte) (int, error) {
	if f.short {
		return f.UploadFile.Write(p[:len(p)/2])
	}
	return 0, f.writeErr
}
func (f *failingUploadFile) Close() error {
	f.closes.Add(1)
	err := f.UploadFile.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

func TestUploadFailureRetiresAndRetries(t *testing.T) {
	for _, kind := range []string{"write", "short write", "close", "missing part"} {
		t.Run(kind, func(t *testing.T) {
			f := newLifecycleFixture(t)
			size := 4
			if kind == "close" || kind == "missing part" {
				size = 0
			}
			id := f.begin(t, map[string]any{"name": "failed.txt", "size": size})
			up := f.u.lookup(id)
			file := &failingUploadFile{UploadFile: up.f, short: kind == "short write", writeErr: errors.New("synthetic write failure")}
			if kind == "close" {
				file.closeErr = errors.New("synthetic close failure")
			}
			up.f = file
			part := file.Name()
			if kind == "missing part" {
				if err := os.Remove(part); err != nil {
					t.Fatal(err)
				}
			}
			method := "chunk"
			if size == 0 {
				method = "end"
			}
			var err error
			if method == "chunk" {
				_, err = f.u.Chunk(id, 0, []byte("data"))
			} else {
				_, err = f.u.EndFile(id, time.Now())
			}
			if err == nil {
				t.Fatal("failed storage operation succeeded")
			}
			assertRetired(t, f.u, id, part)
			if file.closes.Load() != 1 {
				t.Errorf("closed part %d times", file.closes.Load())
			}
			retry := f.begin(t, map[string]any{"name": "failed.txt", "size": 0})
			if err := f.call(t, "end", map[string]any{"upload_id": retry}, nil); err != nil {
				t.Fatalf("new upload after failure: %v", err)
			}
		})
	}
}

func TestAbortedChunkCannotPublish(t *testing.T) {
	f := newLifecycleFixture(t)
	data := bytes.Repeat([]byte("x"), 8)
	id := f.begin(t, map[string]any{"name": "cancelled.txt", "size": len(data)})
	gate, part := gateUpload(t, f.u, id, false)
	done := make(chan error, 1)
	go func() { _, e := f.u.Chunk(id, 0, data); done <- e }()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("chunk write never entered the gate")
	}
	f.u.Abort(id)
	close(gate.release)
	if err := awaitUpload(t, done); err == nil {
		t.Fatal("canceled chunk reported success")
	}
	if _, err := f.u.Chunk(id, 8, []byte("x")); !errors.Is(err, UploadRetired) {
		t.Fatalf("late chunk published: %v", err)
	}
	if _, err := f.u.EndFile(id, time.Now()); !errors.Is(err, UploadRetired) {
		t.Fatalf("end after abort published: %v", err)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatalf("part file remains: %v", err)
	}
	entries, _ := os.ReadDir(f.home)
	for _, e := range entries {
		if e.Name() == "cancelled.txt" {
			t.Fatalf("a canceled chunk published %s", e.Name())
		}
	}
}
