package assistant

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// A track's SPACE.md, read and written for the manager (#13472, nodeproto.TrackSpaceMD, docs/assistant/health.md
// "Tracks and kinds"): the whole file the user edits in the apps, refused when it changes a block Persona manages or
// its markers (byte for byte) or when the file changed since it was read; and the state block alone, which the track's
// conversations replace (space_state_update), leaving every other byte as it was. Every write first keeps the file it
// replaces in .space/history/, the latest SpaceHistoryKeep of them. The file is read without following a link and
// written atomically.

// SpaceMDCodec translates SPACE.md content, digests and managed-block edits for SpaceMDCall.
type SpaceMDCodec interface {
	Read(content string) (digest, state string)
	ApplyHumanEdit(old, content string) (next, refused string)
	ApplyStateUpdate(old, state string) (next, refused string)
}

// SpaceHistoryKeep is how many earlier SPACE.md files .space/history/ keeps.
const SpaceHistoryKeep = 20

// spaceMDMu makes each SPACE.md call's read and write one step: two writers never base on the same file.
var spaceMDMu sync.Mutex

// errSpaceMDTooLarge: the SPACE.md is over SpaceMDLimit; it is edited on the computer, not here.
var errSpaceMDTooLarge = errors.New("SPACE.md is larger than 64 KB")

// SpaceMDCall does c in track directory dir using codec for document parsing/edits and now for backup timestamps
// (defaulting to time.Now when nil).
func SpaceMDCall(dir string, c assistantwire.SpaceMDCall, codec SpaceMDCodec, now func() time.Time) (assistantwire.SpaceMD, error) {
	if codec == nil {
		return assistantwire.SpaceMD{}, errors.New("assistant.space_md: missing codec")
	}
	if err := CheckSpaceDir(dir, c.Slug); err != nil {
		return assistantwire.SpaceMD{}, err
	}
	switch fi, err := os.Lstat(dir); {
	case errors.Is(err, os.ErrNotExist):
		return assistantwire.SpaceMD{Refused: assistantwire.SpaceMDMissing}, nil
	case err != nil:
		return assistantwire.SpaceMD{}, err
	case !fi.IsDir():
		return assistantwire.SpaceMD{}, fmt.Errorf("%s: not a folder", dir)
	}
	spaceMDMu.Lock()
	defer spaceMDMu.Unlock()
	path := filepath.Join(dir, "SPACE.md")
	old, err := readSpaceMDWhole(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return assistantwire.SpaceMD{Refused: assistantwire.SpaceMDMissing}, nil
	case errors.Is(err, errSpaceMDTooLarge):
		return assistantwire.SpaceMD{Refused: assistantwire.SpaceMDTooLarge}, nil
	case err != nil:
		return assistantwire.SpaceMD{}, err
	}
	cur := spaceMDOf(codec, old)
	refused := func(why string) (assistantwire.SpaceMD, error) {
		cur.Refused = why
		return cur, nil
	}
	var next, why string
	switch c.Op {
	case assistantwire.SpaceMDGet:
		return cur, nil
	case assistantwire.SpaceMDPutHuman:
		if c.BaseDigest != cur.Digest {
			return refused(assistantwire.SpaceMDStale)
		}
		next, why = codec.ApplyHumanEdit(old, c.Content)
	case assistantwire.SpaceMDPutState:
		next, why = codec.ApplyStateUpdate(old, c.State)
	default:
		return assistantwire.SpaceMD{}, fmt.Errorf("assistant.space_md: unknown op %q", c.Op)
	}
	if why != "" {
		return refused(why)
	}
	if next == old {
		return cur, nil // nothing changes: no write, no backup
	}
	if err := backupSpaceMD(dir, old, now); err != nil {
		return assistantwire.SpaceMD{}, err
	}
	if err := writeFileAtomic(path, []byte(next)); err != nil {
		return assistantwire.SpaceMD{}, err
	}
	return spaceMDOf(codec, next), nil
}

// readSpaceMDWhole reads a track's SPACE.md whole, as ReadSpaceMD does (a plain file, never through a link), or
// errSpaceMDTooLarge.
func readSpaceMDWhole(path string) (string, error) {
	f, err := nodekit.OpenNoBlock(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s: not a plain file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, SpaceMDLimit+1))
	if err != nil {
		return "", err
	}
	if len(b) > SpaceMDLimit {
		return "", errSpaceMDTooLarge
	}
	return string(b), nil
}

// spaceMDOf is content as the manager is answered it.
func spaceMDOf(codec SpaceMDCodec, content string) assistantwire.SpaceMD {
	digest, state := codec.Read(content)
	return assistantwire.SpaceMD{Content: content, Digest: digest, State: state}
}

// backupSpaceMD keeps old in dir's .space/history/ as SPACE-<UTC time>.md, then the latest SpaceHistoryKeep only.
func backupSpaceMD(dir, old string, now func() time.Time) error {
	hist := filepath.Join(dir, ".space", "history")
	if err := os.MkdirAll(hist, 0o700); err != nil {
		return err
	}
	for _, p := range []string{filepath.Join(dir, ".space"), hist} {
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
			return fmt.Errorf("%s: not a folder", p)
		}
	}
	if now == nil {
		now = time.Now
	}
	t := now().UTC()
	var path string
	for {
		path = filepath.Join(hist, "SPACE-"+t.Format("20060102T150405.000000000Z")+".md")
		_, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return err
		}
		t = t.Add(time.Nanosecond) // the names sort in time order: never two of one name
	}
	if err := writeFileAtomic(path, []byte(old)); err != nil {
		return err
	}
	entries, err := os.ReadDir(hist)
	if err != nil {
		return err
	}
	var kept []string
	for _, e := range entries { // by name, so oldest first
		if name := e.Name(); e.Type().IsRegular() && strings.HasPrefix(name, "SPACE-") && strings.HasSuffix(name, ".md") {
			kept = append(kept, name)
		}
	}
	for _, name := range kept[:max(0, len(kept)-SpaceHistoryKeep)] {
		if err := os.Remove(filepath.Join(hist, name)); err != nil {
			return err
		}
	}
	return nil
}
