package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// EditHost is the node composition root's path and write-guard surface for the
// file edit owner. The owner runs rename/move/trash/restore mechanics; the root
// keeps the security guards and platform-open semantics.
type EditHost interface {
	Home() string
	RealPath(path string) (string, error)
	OffLimitsResolved(path string) error
	ExplainDenied(path string, err error) error
	Writable(real string) error
	WritableTree(real string) error
	WritableDir(path, cwd string) (shown, real string, err error)
	IsHome(path string) bool
	RenameExclusive(from, to string) error
}

// EditLogHost is the optional logging surface for edit operations.
type EditLogHost interface {
	Logf(format string, args ...any)
}

// Editor owns file rename, move, trash and restore operations for one node.
type Editor struct {
	host EditHost
	log  EditLogHost
}

// NewEditor builds the file edit owner over the root guard and log hosts.
func NewEditor(host EditHost, log EditLogHost) *Editor {
	return &Editor{host: host, log: log}
}

// editEntry is a file or folder to change. The folder it is in is resolved like a listing (links followed); the
// name itself is not, so a link is renamed, moved or trashed as the link.
type editEntry struct {
	shown string // the path as the app gave it, for the answers
	real  string // its folder's real path + its name
	info  os.FileInfo
}

func editReadOnly(path string) error {
	return &rpc.Error{Code: proto.CodeReadOnly, Message: fmt.Sprintf("%s is read-only from the phone (only folders in the home are writable)", path)}
}

func (e *Editor) Entry(path, cwd string) (editEntry, error) {
	shown, ok := ExactPathTrimSlash(path)
	if !ok {
		return editEntry{}, errors.New("empty path")
	}
	abs := ExpandExactPath(shown, e.host.Home(), cwd)
	if abs == "" {
		return editEntry{}, errors.New("empty path")
	}
	abs = AbsLocal(abs)
	parent, err := e.host.RealPath(filepath.Dir(abs))
	if err != nil {
		return editEntry{}, e.host.ExplainDenied(shown, err)
	}
	real := filepath.Join(parent, filepath.Base(abs))
	if real == parent || e.host.IsHome(real) { // "/" or the home itself
		return editEntry{}, editReadOnly(shown)
	}
	if err := e.host.Writable(real); err != nil {
		return editEntry{}, err
	}
	info, err := os.Lstat(real)
	if errors.Is(err, os.ErrNotExist) {
		return editEntry{}, browserNotFoundError(shown)
	}
	if err != nil {
		return editEntry{}, e.host.ExplainDenied(shown, err)
	}
	if info.IsDir() {
		if err := e.host.WritableTree(real); err != nil {
			return editEntry{}, err
		}
	}
	return editEntry{shown: shown, real: real, info: info}, nil
}

// ExplainRename words the errors a rename across folders gives.
func ExplainRename(shown string, err error) error {
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("%s is on another disk; moving between disks isn't supported", shown)
	}
	return err
}

func (e *Editor) RenameFile(path, cwd, name string) (map[string]any, error) {
	if err := machinefile.CheckEntryName(name); err != nil {
		return nil, err
	}
	en, err := e.Entry(path, cwd)
	if err != nil {
		return nil, err
	}
	shown := machinefile.InFolder(machinefile.FolderOf(en.shown), name)
	to := filepath.Join(filepath.Dir(en.real), name)
	if to == en.real {
		return map[string]any{"path": shown}, nil
	}
	if err := e.host.WritableTree(to); err != nil {
		return nil, err
	}
	if strings.EqualFold(filepath.Base(en.real), name) {
		if st, err := os.Lstat(to); err == nil && os.SameFile(st, en.info) {
			// Only the case changes, on a disk that ignores case: the same file under the other name.
			// Case-only renames must not use exclusive replace: Windows reports the destination exists.
			if err := os.Rename(en.real, to); err != nil {
				return nil, err
			}
			return map[string]any{"path": shown}, nil
		}
	}
	if err := e.host.RenameExclusive(en.real, to); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, errExists(name)
		}
		return nil, err
	}
	e.log.Logf("renamed from the phone: %s", to)
	return map[string]any{"path": shown}, nil
}

// moveFiles moves paths into dir. Without a conflict policy a taken name refuses the whole move before anything
// moves; keep puts it beside as "name 2.ext"; replace moves the one that was there to the trash first (nothing is
// deleted for good) and never replaces a folder.
func (e *Editor) MoveFiles(paths []string, cwd, dir, conflict string) (map[string]any, error) {
	switch conflict {
	case "", proto.UploadConflictReplace, proto.UploadConflictKeep:
	default:
		return nil, fmt.Errorf("unknown conflict %q", conflict)
	}
	if len(paths) == 0 {
		return nil, errors.New("no paths")
	}
	_, realDir, err := e.host.WritableDir(dir, cwd)
	if err != nil {
		return nil, err
	}
	shownDir := TrimTrailingSlashKeepSpace(dir)
	entries := make([]editEntry, 0, len(paths))
	names := map[string]bool{}
	for _, p := range paths {
		en, err := e.Entry(p, cwd)
		if err != nil {
			return nil, err
		}
		if en.info.IsDir() && machinefile.DirIsSameOrSubdir(realDir, en.real, en.info) {
			return nil, fmt.Errorf("%s can't be moved into itself", en.shown)
		}
		name := filepath.Base(en.real)
		if !machinefile.SameRealDir(filepath.Dir(en.real), realDir) {
			if err := e.host.WritableTree(filepath.Join(realDir, name)); err != nil {
				return nil, err
			}
			if names[identity.FoldName(filepath.ToSlash(name))] && conflict != proto.UploadConflictKeep {
				return nil, errExists(name)
			}
			names[identity.FoldName(filepath.ToSlash(name))] = true
			if _, err := os.Lstat(filepath.Join(realDir, name)); err == nil && conflict == "" {
				return nil, errExists(name)
			}
		}
		entries = append(entries, en)
	}
	moved := make([]map[string]string, 0, len(entries))
	for _, en := range entries {
		name := filepath.Base(en.real)
		if machinefile.SameRealDir(filepath.Dir(en.real), realDir) { // already there
			moved = append(moved, map[string]string{"from": en.shown, "to": machinefile.InFolder(shownDir, name)})
			continue
		}
		final, err := e.MoveOne(en, realDir, name, conflict)
		if err != nil {
			return nil, ExplainRename(en.shown, err)
		}
		moved = append(moved, map[string]string{"from": en.shown, "to": machinefile.InFolder(shownDir, final)})
	}
	e.log.Logf("moved from the phone: %d into %s", len(moved), realDir)
	return map[string]any{"moved": moved}, nil
}

// moveOne moves en into realDir as name, or what the conflict policy makes of a taken name; it returns the name used.
func (e *Editor) MoveOne(en editEntry, realDir, name, conflict string) (string, error) {
	to := filepath.Join(realDir, name)
	if err := e.host.WritableTree(to); err != nil {
		return "", err
	}
	var replaced string // the trash id of the destination a replace moved aside
	if conflict == proto.UploadConflictReplace {
		if st, err := os.Lstat(to); err == nil {
			if st.IsDir() || en.info.IsDir() || (machinefile.SameRealDir(filepath.Dir(en.real), realDir) && os.SameFile(st, en.info)) {
				return "", errExists(name)
			}
			if replaced, err = e.ToTrash(to, to); err != nil {
				return "", err
			}
		}
	}
	err := e.host.RenameExclusive(en.real, to)
	if err != nil && replaced != "" {
		// Nothing took the destination's place (the source went away, another file system): it goes back (#1968).
		if _, rerr := e.RestoreFiles([]string{replaced}); rerr != nil {
			return "", fmt.Errorf("%w; %s is in the trash and could not be put back: %v", err, name, rerr)
		}
	}
	if conflict != proto.UploadConflictKeep || !errors.Is(err, os.ErrExist) {
		if errors.Is(err, os.ErrExist) {
			return "", errExists(name)
		}
		return name, err
	}
	stem, ext := KeepNameParts(name, en.info.IsDir())
	for i := 2; i < 1000; i++ {
		candidate := KeepMoveCandidate(stem, ext, i)
		dst := filepath.Join(realDir, candidate)
		if e.host.WritableTree(dst) != nil {
			continue
		}
		if err := e.host.RenameExclusive(en.real, dst); !errors.Is(err, os.ErrExist) {
			return candidate, err
		}
	}
	return "", errExists(name)
}

// verifyTrashDirs refuses symlinked or non-directory trash components below the trash base so a remote
// client cannot redirect file.trash, file.restore, or machine.storage.purge into a protected directory
// by symlinking ~/.Trash, ~/.local/share/Trash/files, or an XDG_DATA_HOME path.
func (e *Editor) VerifyTrashDirs() error {
	home := e.host.Home()
	if home == "" || runtime.GOOS == "windows" {
		return nil
	}
	var chains [][]string
	switch runtime.GOOS {
	case "darwin":
		chains = [][]string{{home, ".Trash"}}
	case "linux":
		if rawBase := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(rawBase) {
			base := filepath.Clean(rawBase)
			// If XDG_DATA_HOME lies inside home (or its symlink-resolved path), verify every component
			// from home down to base so setting XDG_DATA_HOME="$HOME/.local/share" or "$HOME/xdg/data"
			// cannot skip intermediate symlink checks.
			if prefix, relComps, ok := machinefile.HomeSubChain(base, home, localpath.RealHome(home)); ok {
				chains = [][]string{
					append(append([]string{prefix}, relComps...), "Trash", "files"),
					append(append([]string{prefix}, relComps...), "Trash", "info"),
				}
			} else {
				// External XDG_DATA_HOME: verify base itself is not a symlink/non-dir and not off-limits.
				if st, err := os.Lstat(base); err == nil {
					if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
						return editReadOnly(base)
					}
				} else if !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				if resolvedBase, err := e.host.RealPath(AbsLocal(base)); err == nil {
					if err := e.host.OffLimitsResolved(resolvedBase); err != nil {
						return editReadOnly(base)
					}
				} else if !errors.Is(err, fs.ErrNotExist) {
					return editReadOnly(base)
				}
				chains = [][]string{
					{base, "Trash", "files"},
					{base, "Trash", "info"},
				}
			}
		} else {
			chains = [][]string{
				{home, ".local", "share", "Trash", "files"},
				{home, ".local", "share", "Trash", "info"},
			}
		}
	default:
		return nil
	}
	for _, chain := range chains {
		cur := chain[0]
		for _, comp := range chain[1:] {
			cur = filepath.Join(cur, comp)
			st, err := os.Lstat(cur)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
			if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
				return editReadOnly(cur)
			}
		}
	}
	return nil
}

// trashDirs is where this system's trash keeps files, and (freedesktop) the .trashinfo of each: macOS ~/.Trash,
// Linux $XDG_DATA_HOME/Trash or ~/.local/share/Trash. Windows has a Recycle Bin on each drive instead, which toTrash
// and restoreOne find for each item (trash_windows.go), so none here.
func (e *Editor) TrashDirs() (files, info string, err error) {
	home := e.host.Home()
	if home == "" {
		return "", "", errors.New("no home folder")
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, ".Trash"), "", nil
	case "linux":
		base := os.Getenv("XDG_DATA_HOME")
		if !filepath.IsAbs(base) {
			base = filepath.Join(home, ".local", "share")
		}
		return filepath.Join(base, "Trash", "files"), filepath.Join(base, "Trash", "info"), nil
	case "windows":
		return "", "", nil
	}
	return "", "", fmt.Errorf("there is no trash to move files to on %s", runtime.GOOS)
}

func (e *Editor) TrashFiles(paths []string, cwd string) (map[string]any, error) {
	if len(paths) == 0 {
		return nil, errors.New("no paths")
	}
	entries := make([]editEntry, 0, len(paths))
	for _, p := range paths {
		en, err := e.Entry(p, cwd)
		if err != nil {
			return nil, err
		}
		entries = append(entries, en)
	}
	trashed := make([]map[string]string, 0, len(entries))
	for _, en := range entries {
		id, err := e.ToTrash(en.real, en.shown)
		if err != nil {
			if errors.Is(err, syscall.ENAMETOOLONG) {
				err = fmt.Errorf("%s has a name too long for the trash", en.shown)
			}
			return nil, e.UndoTrash(trashed, ExplainRename(en.shown, err))
		}
		trashed = append(trashed, map[string]string{"path": en.shown, "trash_id": id})
	}
	e.log.Logf("moved to the trash from the phone: %d", len(trashed))
	return map[string]any{"trashed": trashed}, nil
}

// undoTrash puts back what a batch already moved when a later one could not go (#3123), so a failed trash changes
// nothing. What can't go back is named, and its trash ids are the error's data, as file.trash gives them, for Undo.
func (e *Editor) UndoTrash(trashed []map[string]string, cause error) error {
	if len(trashed) == 0 {
		return cause
	}
	files, info, err := e.TrashDirs()
	if err != nil {
		return cause // can't happen: the same call just gave toTrash these
	}
	var left []map[string]string
	var names []string
	for _, x := range trashed {
		t, err := machinefile.DecodeTrashID(x["trash_id"])
		if err == nil {
			err = e.RestoreOne(files, info, t)
		}
		if err != nil {
			left = append(left, x)
			names = append(names, x["path"])
		}
	}
	e.log.Logf("put back from the trash after a failed trash: %d of %d", len(trashed)-len(left), len(trashed))
	if len(left) == 0 {
		return cause
	}
	are := "is"
	if len(names) > 1 {
		are = "are"
	}
	data, _ := json.Marshal(map[string]any{"trashed": left})
	return &rpc.Error{Message: fmt.Sprintf("%v; %s %s still in the trash", cause, strings.Join(names, ", "), are), Data: data}
}

// toTrash moves real into the trash under its own name, or "name 2.ext"… when the trash has one; on Linux the
// .trashinfo is written first (it reserves the name, as the freedesktop spec says). On Windows the Recycle Bin names it.
func (e *Editor) ToTrash(real, shown string) (string, error) {
	if runtime.GOOS == "windows" {
		return toRecycleBin(real, shown, e.host.RenameExclusive)
	}
	files, info, err := e.TrashDirs()
	if err != nil {
		return "", err
	}
	if err := e.VerifyTrashDirs(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(files, 0o700); err != nil {
		return "", err
	}
	if info != "" {
		if err := os.MkdirAll(info, 0o700); err != nil {
			return "", err
		}
	}
	name := filepath.Base(real)
	st, lerr := os.Lstat(real)
	stem, ext := KeepNameParts(name, lerr == nil && st.IsDir())
	for i := 1; i < 1000; i++ {
		candidate := name
		if i > 1 {
			candidate = KeepMoveCandidate(stem, ext, i)
		}
		var infoFile string
		if info != "" {
			infoFile = filepath.Join(info, candidate+".trashinfo")
			f, err := os.OpenFile(infoFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if errors.Is(err, os.ErrExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			_, err = fmt.Fprintf(f, "[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: real}).EscapedPath(),
				time.Now().Format("2006-01-02T15:04:05"))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				_ = os.Remove(infoFile)
				return "", err
			}
		}
		err := e.host.RenameExclusive(real, filepath.Join(files, candidate))
		if err != nil && infoFile != "" {
			_ = os.Remove(infoFile)
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return machinefile.TrashID{Name: candidate, Real: real, Shown: shown}.Encode(), nil
	}
	return "", fmt.Errorf("the trash already has too many called %s", name)
}

// restoreFiles puts trashed files back where they were (Undo). A name taken there meanwhile refuses that one.
func (e *Editor) RestoreFiles(ids []string) (map[string]any, error) {
	if len(ids) == 0 {
		return nil, errors.New("no trash_ids")
	}
	files, info, err := e.TrashDirs()
	if err != nil {
		return nil, err
	}
	restored := make([]map[string]string, 0, len(ids))
	for _, s := range ids {
		t, err := machinefile.DecodeTrashID(s)
		if err != nil {
			return nil, err
		}
		if err := e.RestoreOne(files, info, t); err != nil {
			return nil, err
		}
		restored = append(restored, map[string]string{"path": t.Shown})
	}
	e.log.Logf("put back from the trash from the phone: %d", len(restored))
	return map[string]any{"restored": restored}, nil
}

// restoreOne puts t back from the trash folder files (and drops its .trashinfo from info), checking the place again.
// On Windows t is in the Recycle Bin of its drive, with its $I file beside it.
func (e *Editor) RestoreOne(files, info string, t machinefile.TrashID) error {
	leaf := filepath.Base(t.Real)
	if filepath.Dir(t.Real) == t.Real || machinefile.CheckEntryName(leaf) != nil {
		return fmt.Errorf("bad trash_id")
	}
	if runtime.GOOS == "windows" && machinefile.IsWindowsReservedName(leaf) {
		return fmt.Errorf("bad trash_id")
	}
	// Resolve the parent directory directly without ResolvePath/TrimSpace so legitimate directories
	// ending in whitespace (e.g. "~/proj ") are restored to their exact original parent.
	parent := filepath.Dir(t.Real)
	realDir, err := e.host.RealPath(AbsLocal(parent))
	if err != nil {
		return e.host.ExplainDenied(parent, err)
	}
	realDir = localpath.LongPath(realDir)
	if err := e.host.Writable(realDir); err != nil {
		return err
	}
	if st, err := os.Stat(realDir); err != nil {
		return e.host.ExplainDenied(realDir, err)
	} else if !st.IsDir() {
		return fmt.Errorf("%s is not a folder", filepath.Dir(t.Shown))
	}
	target := localpath.LongPath(filepath.Join(realDir, leaf))
	if target == realDir || e.host.IsHome(target) {
		return editReadOnly(t.Shown)
	}
	if err := e.host.WritableTree(target); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if trimmed := strings.TrimRight(leaf, ". "); trimmed != leaf {
			if trimmed == "" || trimmed == "." || trimmed == ".." || machinefile.IsWindowsReservedName(trimmed) {
				return fmt.Errorf("bad trash_id")
			}
			if err := e.host.WritableTree(localpath.LongPath(filepath.Join(realDir, trimmed))); err != nil {
				return err
			}
		}
	}
	if err := e.VerifyTrashDirs(); err != nil {
		return err
	}
	from, infoFile := filepath.Join(files, t.Name), ""
	if info != "" {
		infoFile = filepath.Join(info, t.Name+".trashinfo")
	}
	if runtime.GOOS == "windows" {
		if from, infoFile, err = RecycledAt(target, t.Name); err != nil {
			return browserNotFoundError(t.Shown)
		}
	}
	if _, err := os.Lstat(from); err != nil {
		return browserNotFoundError(t.Shown)
	}
	if err := e.host.RenameExclusive(from, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errExists(leaf)
		}
		return ExplainRename(t.Shown, err)
	}
	if infoFile != "" {
		_ = os.Remove(infoFile)
	}
	return nil
}

// EditCall decodes the four file edit methods and dispatches to the owner.
func (e *Editor) EditCall(method string, params json.RawMessage) (any, error) {
	var p struct {
		Path     string   `json:"path"`
		Paths    []string `json:"paths"`
		Cwd      string   `json:"cwd"`
		Name     string   `json:"name"`
		Dir      string   `json:"dir"`
		Conflict string   `json:"conflict"`
		TrashIDs []string `json:"trash_ids"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("bad params: %w", err)
	}
	switch method {
	case "file.rename":
		return e.RenameFile(p.Path, p.Cwd, p.Name)
	case "file.move":
		return e.MoveFiles(p.Paths, p.Cwd, p.Dir, p.Conflict)
	case "file.trash":
		return e.TrashFiles(p.Paths, p.Cwd)
	case "file.restore":
		return e.RestoreFiles(p.TrashIDs)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}

// RestoreForCopy implements trashMover for the copy engine's rollback.
func (e *Editor) RestoreForCopy(ids []string) error {
	_, err := e.RestoreFiles(ids)
	return err
}
