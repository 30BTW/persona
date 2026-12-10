package node

import (
	"cmp"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

const (
	skillInspectFileLimit = 256 << 10
	skillInspectMaxFiles  = 100
	skillInspectMaxVisits = 512
)

// The skills.inspect node RPC (#28794). Not bound to a session, so it is answered from the method table
// (node_methods.go), not a case in Node.handleMethod.
func init() { nodeRPC(assistantwire.DeviceSkillInspect, (*Node).inspectSkillRPC) }

// inspectSkillRPC answers the skills.inspect node RPC with inspectSkill.
func (n *Node) inspectSkillRPC(ctx context.Context, in assistantwire.SkillInspectRequest) (assistantwire.SkillInspection, error) {
	return n.inspectSkill(ctx, in), nil
}

func (n *Node) inspectSkill(ctx context.Context, in assistantwire.SkillInspectRequest) assistantwire.SkillInspection {
	out := assistantwire.SkillInspection{Status: assistantwire.SkillInspectNotFound, Files: []assistantwire.SkillInspectFile{}}
	if !assistantwire.ValidSkillInspectFile(in.File) {
		return out
	}
	switch in.Scope {
	case assistantwire.SkillInspectShared:
		source, embedded, dir := assistantskills.LocateSharedSkill(assistantskills.UserDir(), n.skillSelection(in.Cwd), in.Name)
		out.Source = source
		if embedded != nil {
			inspectSkillFiles(ctx, embedded, embedded.Open, in.File, &out)
		} else if dir != "" {
			inspectDiskSkill(ctx, dir, in.File, &out)
		}
	case assistantwire.SkillInspectCLI:
		if !shellcmd.NameRe.MatchString(in.Launcher) {
			out.Status = assistantwire.SkillInspectUnavailable
			return out
		}
		catalog, err := n.skillCatalog(ctx, skillCatalogRequest{Owner: in.Owner, Machine: in.Machine.String(), Cwd: in.Cwd,
			Launcher: in.Launcher, ConfigDir: in.ConfigDir, readOnly: true})
		if err != nil {
			out.Status = assistantwire.SkillInspectUnavailable
			return out
		}
		var dir string
		for _, skill := range catalog.Skills {
			if skill.Name == in.Name {
				if dir != "" {
					out.Status = assistantwire.SkillInspectUnavailable // the name identifies more than one skill
					return out
				}
				dir = skill.Directory
			}
		}
		if dir != "" {
			out.Source = assistantwire.SkillInspectLocalCLI
			inspectDiskSkill(ctx, dir, in.File, &out)
		}
	}
	return out
}

func inspectDiskSkill(ctx context.Context, dir, file string, out *assistantwire.SkillInspection) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return
	}
	root, err := os.OpenRoot(realDir)
	if err != nil {
		return
	}
	defer root.Close()
	open := func(name string) (fs.File, error) {
		real, err := filepath.EvalSymlinks(filepath.Join(realDir, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(realDir, real)
		if err != nil || !assistantwire.ValidSkillInspectFile(filepath.ToSlash(rel)) {
			return nil, fs.ErrPermission
		}
		if st, err := root.Lstat(rel); err != nil || !st.Mode().IsRegular() {
			return nil, fs.ErrPermission
		}
		// Root keeps the open confined even if a path changes after canonicalization.
		return openNoBlockInRoot(root, rel)
	}
	inspectSkillFiles(ctx, root.FS(), open, file, out)
}

func inspectSkillFiles(ctx context.Context, files fs.FS, open func(string) (fs.File, error), file string, out *assistantwire.SkillInspection) {
	add := func(path string) bool {
		content, size, ok := readSkillText(open, path)
		if !ok {
			return false
		}
		out.Files = append(out.Files, assistantwire.SkillInspectFile{Path: path, SizeBytes: size})
		out.TotalBytes += size
		if path == file {
			out.Status = assistantwire.SkillInspectReady
			out.ActiveFile, out.Content, out.ContentBytes = path, string(content), size
			out.Truncated = int64(len(content)) < size
		}
		return true
	}
	if !add(assistantwire.SkillInspectEntry) {
		return
	}
	const refs = assistantwire.SkillInspectRefs
	if st, err := fs.Lstat(files, refs); err != nil || !st.IsDir() {
		return
	}
	visits := 0
	_ = fs.WalkDir(files, refs, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil || len(out.Files) == skillInspectMaxFiles || visits == skillInspectMaxVisits {
			return fs.SkipAll
		}
		visits++
		if err != nil || path == refs {
			return nil
		}
		if !assistantwire.ValidSkillInspectFile(path) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() || entry.Type()&fs.ModeSymlink != 0 {
			add(path)
		}
		return nil
	})
	slices.SortFunc(out.Files[1:], func(a, b assistantwire.SkillInspectFile) int { return cmp.Compare(a.Path, b.Path) })
}

func readSkillText(open func(string) (fs.File, error), path string) ([]byte, int64, bool) {
	f, err := open(path)
	if err != nil {
		return nil, 0, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, 0, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, skillInspectFileLimit))
	if err != nil {
		return nil, 0, false
	}
	size := int64(len(raw))
	if len(raw) == skillInspectFileLimit {
		size = max(size, st.Size())
	}
	for offset := 0; offset < len(raw); {
		r, width := utf8.DecodeRune(raw[offset:])
		if r == utf8.RuneError && width == 1 {
			if size > int64(len(raw)) && !utf8.FullRune(raw[offset:]) {
				return raw[:offset], size, true
			}
			return nil, 0, false
		}
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' && r != '\f' {
			return nil, 0, false
		}
		offset += width
	}
	return raw, size, true
}
