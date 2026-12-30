package execpolicy

import (
	"cmp"
	"maps"
	"os"

	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

type shellVarScope struct {
	credVars map[string]bool
	dirs     shellDirState
}

// Bindings are immutable so directory changes and scope clones can share them.
// Each directory frame owns its bindings, even if two frames have the same cwd.
type shellBindings struct {
	values     map[string]shellWordVariant
	totalBytes int
}

func newShellVarScope(baseCwd, home string) *shellVarScope {
	s := &shellVarScope{credVars: map[string]bool{}, dirs: newShellDirState(baseCwd)}
	values := map[string]shellWordVariant{
		"HOME": {text: cmp.Or(home, "$HOME")},
	}
	if tmpDir := cmp.Or(os.Getenv("TMPDIR"), os.TempDir()); tmpDir != "" {
		values["TMPDIR"] = shellWordVariant{text: tmpDir}
	}
	b := &shellBindings{values: values}
	for name, v := range values {
		if len(v.text) > maxTaintVarBytes {
			delete(values, name)
		} else {
			b.totalBytes += len(v.text)
		}
	}
	s.dirs.frames[0].bindings = b
	return s
}

func (s *shellVarScope) clone() *shellVarScope {
	return &shellVarScope{credVars: maps.Clone(s.credVars), dirs: s.dirs.clone()}
}

func (s *shellVarScope) withFrames(dirs shellDirState) *shellVarScope {
	return &shellVarScope{credVars: maps.Clone(s.credVars), dirs: dirs}
}

func (s *shellVarScope) mergeBranch(other *shellVarScope) {
	if other == nil || other == s {
		return
	}
	s.dirs.merge(other.dirs)
	for k := range other.credVars {
		if len(s.credVars) >= maxTaintVars {
			break
		}
		s.credVars[k] = true
	}
}

func mergeShellScopes(a, b *shellVarScope) *shellVarScope {
	if a == nil {
		return b
	}
	if b == nil || a == b {
		return a
	}
	merged := a.clone()
	merged.mergeBranch(b)
	return merged
}

func (f shellDirFrame) binding(name string) (shellWordVariant, bool) {
	if f.bindings == nil {
		return shellWordVariant{}, false
	}
	v, ok := f.bindings.values[name]
	return v, ok
}

func isDirectoryBinding(name string) bool { return name == "PWD" || name == "OLDPWD" }

func dirValue(slot dirSlot) shellWordVariant {
	if slot.unknown || len(slot.path) > maxTaintVarBytes {
		return shellWordVariant{text: ".", unknownDir: true}
	}
	return shellWordVariant{text: cmp.Or(slot.path, ".")}
}

func (f shellDirFrame) value(name string) (shellWordVariant, bool) {
	if v, ok := f.binding(name); ok {
		return v, !v.dynamic
	}
	return f.implicitDirectoryValue(name)
}

func (f shellDirFrame) implicitDirectoryValue(name string) (shellWordVariant, bool) {
	switch name {
	case "PWD":
		return dirValue(f.cwd), true
	case "OLDPWD":
		if f.hasOld {
			return dirValue(f.oldCwd), true
		}
	}
	return shellWordVariant{}, false
}

func (f shellDirFrame) literalValue(name string) (string, bool) {
	v, ok := f.value(name)
	return v.text, ok && !v.unknownDir
}

func (f *shellDirFrame) updateBinding(name string, v shellWordVariant, store bool) {
	prev, existed := f.binding(name)
	if !store && !existed || store && existed && prev == v {
		return
	}
	var b shellBindings
	if f.bindings != nil {
		b = *f.bindings
	}
	if store && (len(v.text) > maxTaintVarBytes || (!existed && len(b.values) >= maxTaintVars) || b.totalBytes-len(prev.text)+len(v.text) > maxTaintTotalVarBytes) {
		// Reserve an empty marker for an unset or unknown directory override.
		// Dropping it would expose the (different) implicit directory value.
		v = shellWordVariant{dynamic: v.dynamic, unknownDir: !v.dynamic}
		store = isDirectoryBinding(name)
	}
	if !store && !existed {
		return
	}
	b.values = maps.Clone(b.values)
	if store {
		if b.values == nil {
			b.values = make(map[string]shellWordVariant)
		}
		b.values[name] = v
		b.totalBytes += len(v.text)
	} else {
		delete(b.values, name)
	}
	b.totalBytes -= len(prev.text)
	f.bindings = &b
}

func (f *shellDirFrame) unsetBinding(name string) {
	f.updateBinding(name, shellWordVariant{dynamic: true}, isDirectoryBinding(name))
}

// clearBinding removes an explicit binding so implicit directory values can
// show through again, or the variable reads as unset when none exists.
func (f *shellDirFrame) clearBinding(name string) {
	f.updateBinding(name, shellWordVariant{}, false)
}

func (s *shellVarScope) del(name string) {
	for i := range s.dirs.frames {
		s.dirs.frames[i].unsetBinding(name)
	}
}

func (s *shellVarScope) assignWord(name string, word shellWord, appendVal bool) {
	for i := range s.dirs.frames {
		f := &s.dirs.frames[i]
		v := word.variantAt(i)
		if appendVal {
			if prev, ok := f.value(name); ok {
				if len(prev.text)+len(v.text) > maxTaintVarBytes {
					v = shellWordVariant{unknownDir: true}
					if !isDirectoryBinding(name) {
						f.unsetBinding(name)
						continue
					}
				} else {
					v.text = prev.text + v.text
					v.unknownDir = v.unknownDir || prev.unknownDir
				}
			}
		}
		if v.dynamic && isDirectoryBinding(name) {
			v = shellWordVariant{unknownDir: true}
		}
		f.updateBinding(name, v, !v.dynamic)
	}
}

func (s *shellVarScope) saveTemporaryBindings() {
	for i, before := range s.dirs.frames {
		before.dirChanged = false
		s.dirs.frames[i].saved = &before
		s.dirs.frames[i].dirChanged = false
	}
}

func (s *shellVarScope) restoreTemporaryBindings(names []string, parent *shellVarScope, keepDirectoryUpdates bool) {
	if s == nil {
		return
	}
	if len(names) == 0 {
		for i := range s.dirs.frames {
			s.dirs.frames[i].dirChanged = false
		}
		return
	}
	var dirs shellDirState
	for _, f := range s.dirs.frames {
		if before := f.saved; before != nil {
			f.saved = before.saved
			for _, name := range names {
				if keepDirectoryUpdates && isDirectoryBinding(name) && f.dirChanged {
					continue
				}
				// Restore the stored state, including an explicit unset marker.
				if v, ok := before.binding(name); ok {
					f.updateBinding(name, v, true)
					continue
				}
				// A directory change can leave the restored shell variable
				// different from the new implicit value.
				if v, ok := before.implicitDirectoryValue(name); ok {
					if current, known := f.implicitDirectoryValue(name); !known || current != v {
						f.updateBinding(name, v, true)
						continue
					}
				}
				f.clearBinding(name)
			}
		}
		f.dirChanged = false
		dirs.addFrame(f)
	}
	s.dirs = dirs
	for _, name := range names {
		delete(s.credVars, name)
		if parent.credVars[name] && len(s.credVars) < maxTaintVars {
			s.credVars[name] = true
		}
	}
}

func (s *shellVarScope) decodeForFrame(w *syntax.Word, f shellDirFrame, alternatives []shellDirFrame) (v shellWordVariant, credRef, varies bool) {
	expanded := 0
	v.text, v.dynamic, _ = shellcmd.DecodeWord(w, func(name string, _ bool) (string, bool) {
		credRef = credRef || s.credVars[name] || isSensitiveEnvVar(name)
		value, ok := f.value(name)
		if !varies {
			for _, other := range alternatives {
				if candidate, known := other.value(name); candidate != value || known != ok {
					varies = true
					break
				}
			}
		}
		if !ok {
			// A stored unset marker expands to empty when nounset is off.
			// With nounset on, the shell does not reach the command.
			return "", value.dynamic
		}
		if expanded+len(value.text) > maxTaintVarBytes {
			return "", false
		}
		v.unknownDir = v.unknownDir || value.unknownDir
		text := value.text
		if value.unknownDir {
			text = cmp.Or(text, ".")
		}
		expanded += len(text)
		return text, true
	})
	return v, credRef, varies
}

func (s *shellVarScope) decodeShellWord(w *syntax.Word) (shellWord, bool) {
	frames := s.dirs.frames
	if len(frames) == 0 {
		v, cred, _ := s.decodeForFrame(w, shellDirFrame{}, nil)
		return shellWord{text: v.text, dynamic: v.dynamic}, cred
	}
	first, cred, varies := s.decodeForFrame(w, frames[0], frames[1:])
	word := shellWord{text: first.text, dynamic: first.dynamic}
	if !varies {
		if first.unknownDir {
			word.variants = []shellWordVariant{first}
		}
		return word, cred
	}
	for i := 1; i < len(frames); i++ {
		v, _, _ := s.decodeForFrame(w, frames[i], nil)
		if word.variants == nil && v != first {
			word.variants = make([]shellWordVariant, len(frames))
			for j := range word.variants[:i] {
				word.variants[j] = first
			}
		}
		if word.variants != nil {
			word.variants[i] = v
		}
	}
	if word.variants == nil && first.unknownDir {
		word.variants = []shellWordVariant{first}
	}
	if len(word.variants) > 1 {
		word.dynamic = true
	}
	return word, cred
}

func (s *shellVarScope) decodeWord(w *syntax.Word) (string, bool, bool) {
	word, cred := s.decodeShellWord(w)
	return word.text, word.dynamic, cred
}
