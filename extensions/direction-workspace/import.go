package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// importPilot discovers direction folders without following paths from the
// mapping or Markdown. The destination must be outside the read-only tree.
func (s store) importPilot(root string) ([]string, error) {
	if s == "" {
		return nil, errors.New("set PERSONA_EXTENSION_DATA")
	}
	src, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	src, err = filepath.EvalSymlinks(src)
	if err != nil {
		return nil, err
	}
	dst, err := filepath.Abs(string(s))
	if err != nil {
		return nil, err
	}
	// Resolve the nearest existing ancestor before creating any directories.
	parent := dst
	for {
		_, err := os.Lstat(parent)
		if !errors.Is(err, os.ErrNotExist) {
			break
		}
		parent = filepath.Dir(parent)
	}
	real, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, err
	}
	suffix, err := filepath.Rel(parent, dst)
	if err != nil {
		return nil, err
	}
	dst = filepath.Join(real, suffix)
	if rel, err := filepath.Rel(src, dst); err != nil || filepath.IsLocal(rel) {
		return nil, errors.New("data directory must be outside the pilot")
	}
	if rel, err := filepath.Rel(filepath.Join(dst, "directions"), src); err != nil || filepath.IsLocal(rel) {
		return nil, errors.New("pilot overlaps workspace storage")
	}
	tree, err := os.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	var pending []workspace
	seen := map[string]bool{}
	err = fs.WalkDir(tree.FS(), ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && path.Base(file) == "direction.json" {
			w, err := parsePilot(tree.FS(), path.Dir(file))
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			if seen[w.ID] {
				return errors.New("duplicate workspace ID")
			}
			seen[w.ID] = true
			pending = append(pending, w)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(pending) == 0 {
		return nil, errors.New("no direction.json found")
	}
	var ids []string
	for _, incoming := range pending {
		err = s.update(incoming.ID, true, func(w *workspace) error {
			if w.Imported == incoming.Imported {
				return unchanged
			}
			if w.Title != "" {
				return errors.New("workspace already exists with different data")
			}
			*w = incoming
			return nil
		})
		if err != nil {
			return ids, fmt.Errorf("%s: %w", incoming.ID, err)
		}
		ids = append(ids, incoming.ID)
	}
	return ids, nil
}

type pilotMeta struct {
	Stable    string `json:"stable_workspace_id"`
	Workspace string `json:"workspace_id"`
	Direction string `json:"direction_id"`
	ID        string `json:"id"`
	Title     string `json:"title"`
	Name      string `json:"name"`
	binding
}

// mapping accepts a keyed map or a list of direction records.
// A path in the mapping is never opened.
func mapping(raw []byte, keys ...string) (binding, error) {
	var list []pilotMeta
	if json.Unmarshal(raw, &list) == nil {
		var match binding
		for _, item := range list {
			for _, key := range []string{item.Stable, item.Workspace, item.Direction, item.ID} {
				if key != "" && slices.Contains(keys, key) {
					if match.Project != "" && match != item.binding {
						return binding{}, errors.New("ambiguous project mapping")
					}
					match = item.binding
					break
				}
			}
		}
		return match, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return binding{}, err
	}
	for _, group := range []string{"directions", "projects", "workspaces"} {
		if nested, ok := m[group]; ok {
			return mapping(nested, keys...)
		}
	}
	for _, key := range keys {
		v, ok := m[key]
		if !ok || key == "" {
			continue
		}
		var b binding
		if json.Unmarshal(v, &b.Project) == nil {
			return b, nil
		}
		if err := json.Unmarshal(v, &b); err != nil {
			return binding{}, err
		}
		return b, nil
	}
	return binding{}, nil
}

func parsePilot(tree fs.FS, dir string) (workspace, error) {
	var w workspace
	data, err := fs.ReadFile(tree, path.Join(dir, "direction.json"))
	if err != nil {
		return w, err
	}
	var m pilotMeta
	if err = json.Unmarshal(data, &m); err != nil {
		return w, err
	}
	w.ID = cmp.Or(m.Stable, m.Workspace, m.Direction, m.ID, path.Base(dir))
	if !validID.MatchString(w.ID) {
		return w, errors.New("invalid workspace ID")
	}
	w.Title = cmp.Or(m.Title, m.Name, w.ID)
	w.binding = m.binding
	for at := dir; ; at = path.Dir(at) {
		mappingFile, err := fs.ReadFile(tree, path.Join(at, "projects.json"))
		if err == nil {
			b, err := mapping(mappingFile, w.ID, m.Direction, m.ID, path.Base(dir))
			if err != nil {
				return w, err
			}
			if b.Project != "" && w.Project != "" && b.Project != w.Project {
				return w, errors.New("conflicting project bindings")
			}
			w.Project = cmp.Or(w.Project, b.Project)
			w.Name = cmp.Or(w.Name, b.Name)
			w.Revision = max(w.Revision, b.Revision)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return w, err
		}
		if at == "." {
			break
		}
	}
	if w.Project != "" {
		w.Revision = max(1, w.Revision)
	} else if w.Name != "" || w.Revision < 0 {
		return w, errors.New("invalid binding")
	}
	for _, name := range []string{"CURRENT.md", "DECISIONS.md", "INDEX.md", "FILES.md"} {
		raw, err := fs.ReadFile(tree, path.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return w, err
		}
		if name == "CURRENT.md" {
			w.Current = string(raw)
			continue
		}
		if err = w.markdown(name, string(raw)); err != nil {
			return w, fmt.Errorf("%s: %w", name, err)
		}
	}
	encoded, err := json.Marshal(w)
	if err != nil {
		return w, err
	}
	w.Imported = digest(string(encoded))
	return w, nil
}

var link = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
var isoDate = regexp.MustCompile(`\b\d{4}-\d\d-\d\d\b`)

// markdown recognizes named table columns. Unstructured decisions stay
// proposals and imported artifacts are private until explicitly curated.
func (w *workspace) markdown(name, text string) error {
	var header []string
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			header = nil
			continue
		}
		row := map[string]string{}
		desc := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "- "), "* "))
		if strings.HasPrefix(line, "|") {
			cells := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|"), "|")
			if len(header) == 0 {
				for _, h := range cells {
					header = append(header, strings.ToLower(strings.TrimSpace(h)))
				}
				continue
			}
			if strings.Trim(line, "|-: ") == "" {
				continue
			}
			if len(cells) != len(header) {
				return fmt.Errorf("invalid table row %d", n+1)
			}
			for i, v := range cells {
				row[header[i]] = strings.TrimSpace(v)
			}
			desc = cmp.Or(row["text"], row["decision"], row["summary"], row["title"], row["file"], line)
		} else {
			header = nil
		}
		id := cmp.Or(row["id"], fmt.Sprintf("%s-%d", strings.TrimSuffix(name, ".md"), n+1))
		if name == "DECISIONS.md" {
			d := decision{id, desc, cmp.Or(row["status"], "proposed"), cmp.Or(row["reason"], "Imported from DECISIONS.md"), row["supersedes_id"]}
			if !validID.MatchString(id) || w.find(id) != nil {
				return errors.New("invalid or duplicate decision ID")
			}
			switch d.Status {
			case "proposed", "confirmed", "withdrawn", "superseded":
			default:
				return errors.New("unknown decision status")
			}
			w.Decisions = append(w.Decisions, d)
			continue
		}
		src := cmp.Or(row["source"], row["path"], name)
		if parts := link.FindStringSubmatch(desc); parts != nil {
			desc = parts[1]
			src = parts[2]
		}
		a := artifact{ID: id, Summary: desc, Source: src, Status: cmp.Or(row["status"], "imported"), Date: cmp.Or(row["date"], isoDate.FindString(line))}
		if !validID.MatchString(id) {
			return errors.New("invalid artifact ID")
		}
		for _, old := range w.Index {
			if old.ID == id {
				return errors.New("duplicate artifact ID")
			}
		}
		w.Index = append(w.Index, a)
	}
	for _, d := range w.Decisions {
		if d.Supersedes != "" && (d.Status == "confirmed" || d.Status == "superseded") {
			prior := w.find(d.Supersedes)
			if prior == nil || prior.ID == d.ID || prior.Status != "confirmed" && prior.Status != "superseded" {
				return errors.New("invalid supersession")
			}
			prior.Status = "superseded"
		}
	}
	return nil
}
