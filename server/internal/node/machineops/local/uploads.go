package local

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// UploadFS is the filesystem operations the upload owner needs from the
// composition root. The root implements them over the node's path guard and
// the shared workspace helpers; the owner keeps upload state and locking.
type UploadFS interface {
	// RenamePart commits the part file with the no-overwrite flag when set.
	RenamePart(from, to string, noReplace bool) error
	// UnpackStaging extracts the zip into a staging directory.
	UnpackStaging(zipPath, dir string) (staging string, files, skipped int, err error)
	// PlaceUnpacked moves the staged folder to its final name after the owner
	// has re-checked retirement under the upload lock.
	PlaceUnpacked(staging, dir, name, conflict string, check func(string) error) (placed string, err error)
}

// Uploads is the single owner of in-flight upload sessions for one connection.
type Uploads struct {
	fs   UploadFS
	mu   sync.Mutex
	open map[string]*upload
}

// NewUploads builds an empty registry. fs supplies the filesystem commit ops.
func NewUploads(fs UploadFS) *Uploads { return &Uploads{fs: fs} }

// UploadFile is the part file owned by one upload operation at a time.
type UploadFile interface {
	Write([]byte) (int, error)
	Close() error
	Name() string
}

type upload struct {
	// mu protects lifecycle state; busy grants one caller exclusive file ownership.
	// Lock it before Uploads.mu; the registry lock never covers disk I/O.
	mu      sync.Mutex
	busy    bool
	retired bool
	epoch   uint64
	closed  bool // only the file owner closes it

	name    string // as the phone sent it
	size    int64
	written int64
	f       UploadFile
	idle    *time.Timer
	random  bool // the final name starts with a random prefix instead of ending in a timestamp

	// into: a folder the app is browsing (dest=dir): the file keeps its own name there.
	into     bool
	shown    string
	conflict string
	// want: the hex SHA-256 the bytes must hash to, checked before naming.
	want string
	hash hash.Hash
	// unpack: the bytes are a zip of a folder unpacked under the upload name.
	unpack bool
	// check validates every final path an upload or unpack would create/replace.
	check func(string) error
	// noReplace is the migration's no-overwrite publish mode.
	noReplace bool
}

// BeginIn opens an upload whose part and final file live in dir (one directory,
// so the rename never crosses file systems). random prefixes the final name.
func (u *Uploads) BeginIn(dir, name string, size, limit int64, random bool) (string, error) {
	if err := ValidateUploadSize(size, limit); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".persona-upload-*") // 0600
	if err != nil {
		return "", err
	}
	id := browserRandHex(8)
	up := &upload{name: name, size: size, f: f, random: random}
	up.mu.Lock()
	u.mu.Lock()
	if u.open == nil {
		u.open = map[string]*upload{}
	}
	u.open[id] = up
	u.mu.Unlock()
	u.armLocked(id, up)
	up.mu.Unlock()
	return id, nil
}

func (u *Uploads) lookup(id string) *upload {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.open[id]
}

// Expect records the SHA-256 the bytes must match before the file is named.
func (u *Uploads) Expect(id, want string) error {
	want = strings.ToLower(strings.TrimSpace(want))
	if b, err := hex.DecodeString(want); err != nil || len(b) != sha256.Size {
		return fmt.Errorf("sha256 must be 64 hex digits")
	}
	up := u.lookup(id)
	if up == nil {
		return UploadRetired
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.written > 0 {
		return fmt.Errorf("the upload has begun")
	}
	up.want, up.hash = want, sha256.New()
	return nil
}

// Configure attaches the destination policy chosen by the root boundary.
func (u *Uploads) Configure(id string, into bool, shown, conflict string, unpack bool, check func(string) error, noReplace bool) {
	up := u.lookup(id)
	if up == nil {
		return
	}
	up.mu.Lock()
	up.into, up.shown, up.conflict = into, shown, conflict
	up.unpack, up.check, up.noReplace = unpack, check, noReplace
	up.mu.Unlock()
}

// start keeps the entry discoverable while granting exclusive file ownership.
// Concurrent chunks/end fail as before, without retiring the active operation.
func (u *Uploads) start(id string) (*upload, error) {
	up := u.lookup(id)
	if up == nil {
		return nil, UploadRetired
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.retired {
		return nil, UploadRetired
	}
	if up.busy {
		return nil, fmt.Errorf("upload is busy")
	}
	up.busy = true
	up.stopIdleLocked()
	return up, nil
}

func (up *upload) stopIdleLocked() {
	up.epoch++ // an already-running callback belongs to the previous idle period
	if up.idle != nil {
		up.idle.Stop()
		up.idle = nil
	}
}

func (u *Uploads) armLocked(id string, up *upload) {
	up.stopIdleLocked()
	epoch := up.epoch
	up.idle = time.AfterFunc(UploadIdle, func() { u.expire(id, up, epoch) })
}

// retireLocked never restores an entry. The busy file owner performs cleanup
// after its I/O settles; otherwise cancellation owns cleanup itself.
func (u *Uploads) retireLocked(id string, up *upload) {
	up.retired = true
	up.stopIdleLocked()
	u.mu.Lock()
	if u.open[id] == up {
		delete(u.open, id)
	}
	u.mu.Unlock()
}

func (u *Uploads) expire(id string, up *upload, epoch uint64) {
	up.mu.Lock()
	if up.retired || up.epoch != epoch {
		up.mu.Unlock()
		return
	}
	u.retireLocked(id, up)
	cleanup := !up.busy
	up.mu.Unlock()
	if cleanup {
		up.discard()
	}
}

// Chunk writes one part and returns the number of bytes stored.
func (u *Uploads) Chunk(id string, offset int64, data []byte) (got int64, err error) {
	up, err := u.start(id)
	if err != nil {
		return 0, err
	}
	defer func() {
		up.mu.Lock()
		up.busy = false
		if up.retired && err == nil {
			got, err = 0, UploadRetired
		}
		if err != nil {
			u.retireLocked(id, up)
		} else {
			u.armLocked(id, up)
		}
		cleanup := up.retired
		up.mu.Unlock()
		if cleanup {
			up.discard()
		}
	}()
	if offset != up.written {
		return 0, fmt.Errorf("chunk at %d, expected %d", offset, up.written)
	}
	if int64(len(data)) > up.size-up.written {
		return 0, fmt.Errorf("more data than the %d bytes announced", up.size)
	}
	n, err := up.f.Write(data)
	if err != nil {
		return 0, err
	}
	if n != len(data) {
		return 0, io.ErrShortWrite
	}
	if up.hash != nil {
		up.hash.Write(data)
	}
	up.written += int64(n)
	return up.written, nil
}

// EndFile checks size and checksum and publishes the file, returning its result.
func (u *Uploads) EndFile(id string, now time.Time) (proto.UploadedFile, error) {
	up, err := u.start(id)
	if err != nil {
		return proto.UploadedFile{}, err
	}
	defer func() {
		up.mu.Lock()
		u.retireLocked(id, up)
		up.busy = false
		up.mu.Unlock()
		up.discard()
	}()
	if err := up.close(); err != nil {
		return proto.UploadedFile{}, err
	}
	part := up.f.Name()
	if st, err := os.Stat(part); err != nil || st.Size() != up.size || up.written != up.size {
		return proto.UploadedFile{}, fmt.Errorf("got %d of %d bytes", up.written, up.size)
	}
	sum := ""
	if up.hash != nil {
		if sum = hex.EncodeToString(up.hash.Sum(nil)); sum != up.want {
			return proto.UploadedFile{}, errChecksum(sum, up.want)
		}
	}
	var out proto.UploadedFile
	switch {
	case up.unpack:
		out, err = u.finishUnpack(id, up)
	case up.into:
		out.Path, out.Size, err = u.finishInto(id, up)
	default:
		out.Path, out.Size, err = u.finishTemp(id, up, now)
	}
	if err != nil {
		return proto.UploadedFile{}, err
	}
	out.Name, out.SHA256 = filepath.Base(out.Path), sum
	return out, nil
}

func errChecksum(got, want string) error {
	return &rpc.Error{Code: proto.CodeChecksumMismatch, Message: fmt.Sprintf("the bytes written hash to %s, not to the %s sent; nothing was kept", got, want)}
}

func (u *Uploads) finishTemp(id string, up *upload, now time.Time) (string, int64, error) {
	part := up.f.Name()
	reserve := reserveName
	if up.random {
		reserve = reserveRandomName
	}
	path, err := reserve(filepath.Dir(part), up.name, now)
	if err != nil {
		return "", 0, err
	}
	if err := u.publish(id, up, path); err != nil { // replaces the empty reservation
		_ = os.Remove(path)
		return "", 0, err
	}
	return path, up.size, nil
}

// finishInto gives a dest=dir upload its own name in the folder by conflict policy.
func (u *Uploads) finishInto(id string, up *upload) (string, int64, error) {
	part := up.f.Name()
	dir, name := filepath.Dir(part), up.name
	mode := os.FileMode(0o644)
	var path string
	switch up.conflict {
	case proto.UploadConflictReplace:
		path = localpath.LongPath(filepath.Join(dir, name))
		if up.check != nil {
			if err := up.check(path); err != nil {
				return "", 0, err
			}
		}
		if st, err := os.Lstat(path); err == nil {
			if st.IsDir() {
				return "", 0, errExists(name)
			}
			if st.Mode().IsRegular() {
				mode = st.Mode().Perm() // the replaced file's permissions carry over
			}
		}
	default:
		var err error
		if path, err = ReserveNumberedChecked(dir, name, up.conflict == proto.UploadConflictKeep, up.check, !up.noReplace); err != nil {
			return "", 0, err
		}
	}
	if err := os.Chmod(part, mode); err != nil {
		if up.conflict != proto.UploadConflictReplace && !up.noReplace {
			_ = os.Remove(path)
		}
		return "", 0, err
	}
	if err := u.publish(id, up, path); err != nil {
		if up.conflict != proto.UploadConflictReplace && !up.noReplace {
			_ = os.Remove(path) // the empty reservation
		}
		return "", 0, err
	}
	return filepath.Join(up.shown, filepath.Base(path)), up.size, nil
}

// publish serializes the final rename with cancellation on this upload only.
// A successful rename is the commit point: a later abort cannot undo it.
func (u *Uploads) publish(id string, up *upload, path string) error {
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.retired {
		return UploadRetired
	}
	if up.noReplace && up.check != nil {
		// The trusted manager may have changed since begin, and a parent link may have changed since selection.
		if err := up.check(path); err != nil {
			return err
		}
	}
	if err := u.fs.RenamePart(up.f.Name(), path, up.noReplace); err != nil {
		return err
	}
	u.retireLocked(id, up)
	return nil
}

// Abort cancels an upload and removes its part file when no writer owns it.
func (u *Uploads) Abort(id string) {
	up := u.lookup(id)
	if up == nil {
		return
	}
	up.mu.Lock()
	if up.retired {
		up.mu.Unlock()
		return
	}
	u.retireLocked(id, up)
	cleanup := !up.busy
	up.mu.Unlock()
	if cleanup {
		up.discard()
	}
}

func (up *upload) close() error {
	if up.closed {
		return nil
	}
	up.closed = true
	return up.f.Close()
}

func (up *upload) discard() {
	_ = up.close()
	_ = os.Remove(up.f.Name())
}

// finishUnpack unpacks a zip under the upload name in its folder. Like publish it
// is the commit point: an abort that came first wins, one that comes later changes nothing.
func (u *Uploads) finishUnpack(id string, up *upload) (proto.UploadedFile, error) {
	part := up.f.Name()
	dir := filepath.Dir(part)
	staging, files, skipped, err := u.fs.UnpackStaging(part, dir)
	if err != nil {
		return proto.UploadedFile{}, err
	}
	defer os.RemoveAll(staging) // gone once placed; left only by a failure (or what a merge did not take)
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.retired {
		return proto.UploadedFile{}, UploadRetired
	}
	placed, err := u.fs.PlaceUnpacked(staging, dir, up.name, up.conflict, up.check)
	if err != nil {
		return proto.UploadedFile{}, err
	}
	u.retireLocked(id, up)
	return proto.UploadedFile{Path: filepath.Join(up.shown, filepath.Base(placed)), Size: up.size, Files: files, Skipped: skipped}, nil
}

// reserveName creates an empty 0600 file for name-<time>.ext in dir; on a clash
// within the same second it tries again with a short random suffix.
func reserveName(dir, name string, now time.Time) (string, error) {
	stem, ext := SplitUploadName(cleanUploadName(name))
	base := stem + "-" + now.Format("20060102-150405")
	for i := 0; i < 8; i++ {
		n := base + ext
		if i > 0 {
			n = base + "-" + browserRandHex(2) + ext
		}
		p := localpath.LongPath(filepath.Join(dir, n))
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = f.Close()
			return p, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no free name for %s", name)
}

// reserveRandomName creates an empty 0600 file named <16 hex>-<clean name>.
func reserveRandomName(dir, name string, _ time.Time) (string, error) {
	stem, ext := SplitUploadName(cleanUploadName(name))
	for i := 0; i < 8; i++ {
		p := filepath.Join(dir, browserRandHex(8)+"-"+stem+ext)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = f.Close()
			return p, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no free name for %s", name)
}

func cleanUploadName(name string) string {
	return CleanUploadNameForOS(name, runtime.GOOS == "windows")
}

func errExists(name string) error {
	data, _ := json.Marshal(map[string]any{"name": name})
	return &rpc.Error{Code: proto.CodeExists, Message: fmt.Sprintf("%s already exists", name), Data: data}
}
