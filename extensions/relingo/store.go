package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	stateFile             = "reading.json"
	maxCachedTranslations = 200
	// maxStateBytes bounds reading.json on both read and write. A full saved list
	// with ordinary glosses fits comfortably; a file over the cap is treated as
	// unreadable, and a write that would exceed it is refused and rolled back.
	maxStateBytes = 8 << 20
)

// readingState is the extension's on-disk state: the selected mode, whether the
// extra paragraph is shown, the pasted custom passage, remembered words, and
// translations that already came back from the translator.
type readingState struct {
	Mode         string               `json:"mode"`
	More         bool                 `json:"more"`
	CustomText   string               `json:"custom_text,omitempty"`
	Words        map[string]savedWord `json:"words"`
	Translations map[string]string    `json:"translations,omitempty"`
}

type savedWord struct {
	Lemma    string `json:"lemma"`
	Gloss    string `json:"gloss"`
	At       string `json:"saved_at"`
	Mastered bool   `json:"mastered,omitempty"`
}

type store struct {
	mu         sync.Mutex
	path       string
	persistErr error
	logf       func(string, ...any)
	readingState
}

func openStore(dir string, logf func(string, ...any)) *store {
	s := &store{logf: logf, readingState: readingState{Mode: modeTranslation, Words: map[string]savedWord{}}}
	if dir == "" {
		return s
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.persistErr = errors.New("data directory unavailable")
		logf("state: cannot prepare data directory: %s", pathErrorReason(err))
		return s
	}
	s.path = filepath.Join(dir, stateFile)
	raw, err := readStateFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s
	}
	if err == nil {
		var decoded readingState
		if err = json.Unmarshal(raw, &decoded); err == nil {
			normalized := normalize(decoded)
			if _, merr := marshalState(normalized); merr == nil {
				s.readingState = normalized
				return s
			} else {
				err = merr
			}
		}
	}
	s.setAside(err)
	return s
}

// readStateFile reads reading.json only when it is a regular file within
// maxStateBytes. A symbolic link or oversized file is refused rather than
// followed or read into memory.
func readStateFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxStateBytes {
		return nil, fmt.Errorf("file larger than %d bytes", maxStateBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fst.Mode().IsRegular() || !os.SameFile(info, fst) || fst.Size() > maxStateBytes {
		return nil, errors.New("not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStateBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxStateBytes {
		return nil, fmt.Errorf("file larger than %d bytes", maxStateBytes)
	}
	return raw, nil
}

// pathErrorReason drops the host path an *os.PathError carries, keeping only
// the underlying cause for logging.
func pathErrorReason(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Err != nil {
		return pe.Err.Error()
	}
	return redactStorePath(err.Error(), "")
}

// setAside moves an unreadable state file to the first free reading.json.corrupt
// name without overwriting earlier backups or following links, and logs the
// reason without host paths.
func (s *store) setAside(err error) {
	reason := redactStorePath(fmt.Sprint(err), s.path)
	backup := s.path + ".corrupt"
	for i := 1; ; i++ {
		_, statErr := os.Lstat(backup)
		if errors.Is(statErr, os.ErrNotExist) {
			break
		}
		if statErr != nil || i > 99 {
			s.logf("state: %s unreadable (%s), and no free backup name remained", stateFile, reason)
			return
		}
		backup = fmt.Sprintf("%s.corrupt.%d", s.path, i)
	}
	if rerr := os.Rename(s.path, backup); rerr != nil {
		s.logf("state: %s unreadable (%s), and it could not be moved aside: %s", stateFile, reason, redactStorePath(rerr.Error(), s.path))
	} else {
		s.logf("state: %s unreadable (%s), moved aside to %s", stateFile, reason, filepath.Base(backup))
	}
}

// redactStorePath replaces the data directory and state file path in an error
// text so messages shown or logged never carry the host's absolute paths. Both
// plain and quoted/escaped forms are replaced, since formatted errors escape
// Windows backslashes.
func redactStorePath(msg, path string) string {
	if path == "" {
		return msg
	}
	replace := func(text, target, with string) string {
		if target == "" {
			return text
		}
		text = strings.ReplaceAll(text, strconv.Quote(target), with)
		if escaped := strings.ReplaceAll(target, `\`, `\\`); escaped != target {
			text = strings.ReplaceAll(text, escaped, with)
		}
		return strings.ReplaceAll(text, target, with)
	}
	msg = replace(msg, path, stateFile)
	if dir := filepath.Dir(path); dir != "" && dir != "." && dir != string(filepath.Separator) {
		msg = replace(msg, dir, "data directory")
	}
	return msg
}

func normalize(in readingState) readingState {
	if in.Mode != modeVocabulary {
		in.Mode = modeTranslation
	}
	if cleaned, status := cleanCustomText(in.CustomText); status != customTextEmpty {
		if status == customTextTooLong {
			cleaned = strings.TrimSpace(clipRunes(cleaned, maxCustomTextRunes))
		}
		in.CustomText = cleaned
	} else {
		in.CustomText = ""
	}
	if in.Words == nil {
		in.Words = map[string]savedWord{}
	}
	lemmas := make([]string, 0, len(in.Words))
	for lemma, word := range in.Words {
		if !surfaceOK(lemma) || word.Lemma != lemma || word.Gloss == "" {
			continue
		}
		lemmas = append(lemmas, lemma)
	}
	sort.Strings(lemmas)
	if len(lemmas) > maxSavedWords {
		lemmas = lemmas[:maxSavedWords]
	}
	clean := make(map[string]savedWord, len(lemmas))
	for _, lemma := range lemmas {
		word := in.Words[lemma]
		word.Gloss = clipBytes(word.Gloss, 1800)
		if word.Gloss == "" {
			continue
		}
		clean[lemma] = word
	}
	in.Words = clean
	if in.Translations == nil {
		in.Translations = map[string]string{}
	}
	tkeys := make([]string, 0, len(in.Translations))
	for k, v := range in.Translations {
		if k == "" || v == "" {
			continue
		}
		tkeys = append(tkeys, k)
	}
	sort.Strings(tkeys)
	if len(tkeys) > maxCachedTranslations {
		tkeys = tkeys[:maxCachedTranslations]
	}
	cleanTr := make(map[string]string, len(tkeys))
	for _, k := range tkeys {
		if clipped := clipBytes(in.Translations[k], 1800); clipped != "" {
			cleanTr[k] = clipped
		}
	}
	in.Translations = cleanTr
	return in
}

func (s *store) snapshot() readingState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.copy()
}

func (s *store) copy() readingState {
	out := s.readingState
	out.Words = make(map[string]savedWord, len(s.Words))
	for k, v := range s.Words {
		out.Words[k] = v
	}
	out.Translations = make(map[string]string, len(s.Translations))
	for k, v := range s.Translations {
		out.Translations[k] = v
	}
	return out
}

// validateState checks the capacity limits that apply both to a state read from
// disk and to a state about to be written.
func validateState(st readingState) error {
	if utf8.RuneCountInString(st.CustomText) > maxCustomTextRunes {
		return fmt.Errorf("custom text exceeds %d runes", maxCustomTextRunes)
	}
	if len(st.Words) > maxSavedWords {
		return fmt.Errorf("saved words exceed %d", maxSavedWords)
	}
	for lemma, word := range st.Words {
		if !surfaceOK(lemma) || word.Lemma != lemma || word.Gloss == "" || len(word.Gloss) > 1800 {
			return fmt.Errorf("invalid saved word %q", lemma)
		}
	}
	if len(st.Translations) > maxCachedTranslations {
		return fmt.Errorf("cached translations exceed %d", maxCachedTranslations)
	}
	for k, v := range st.Translations {
		if k == "" || v == "" || len(v) > 1800 {
			return fmt.Errorf("invalid cached translation")
		}
	}
	return nil
}

// marshalState validates st and encodes it in the canonical on-disk form,
// refusing a state whose encoded size exceeds maxStateBytes. Reads and writes
// both use this check, so any accepted state can be written back.
func marshalState(st readingState) ([]byte, error) {
	if err := validateState(st); err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if len(raw) > maxStateBytes {
		return nil, fmt.Errorf("state is %d bytes, more than %d", len(raw), maxStateBytes)
	}
	return raw, nil
}

// writeStateLocked marshals st, enforces maxStateBytes and writes it atomically.
func (s *store) writeStateLocked(st readingState) error {
	raw, err := marshalState(st)
	if err != nil {
		return err
	}
	if s.path == "" {
		if s.persistErr != nil {
			return s.persistErr
		}
		return nil
	}
	return pluginkit.WriteFileAtomic(s.path, raw, 0o600)
}

// commitLocked replaces the in-memory state only after the candidate passes the
// capacity checks and its atomic write succeeds. A failed write leaves the
// previous state and the previous file untouched.
func (s *store) commitLocked(next readingState) bool {
	if err := s.writeStateLocked(next); err != nil {
		s.logf("state: write refused: %s", redactStorePath(err.Error(), s.path))
		return false
	}
	s.readingState = next
	return true
}

func (s *store) setMode(mode string) {
	if mode != modeTranslation && mode != modeVocabulary {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Mode == mode {
		return
	}
	next := s.copy()
	next.Mode = mode
	s.commitLocked(next)
}

func (s *store) toggleMore() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.copy()
	next.More = !next.More
	if !s.commitLocked(next) {
		return s.More
	}
	return next.More
}

// setCustomText stores a cleaned pasted passage. It returns false when the text
// is empty, too long, or cannot be persisted.
func (s *store) setCustomText(text string) bool {
	cleaned, status := cleanCustomText(text)
	if status != customTextOK {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.CustomText == cleaned {
		return true
	}
	next := s.copy()
	next.CustomText = cleaned
	return s.commitLocked(next)
}

// clearCustomText returns the reader to the built-in sample article.
func (s *store) clearCustomText() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.CustomText == "" {
		return true
	}
	next := s.copy()
	next.CustomText = ""
	return s.commitLocked(next)
}

// save remembers lemma. A second save keeps the first record and reports already.
func (s *store) save(lemma, gloss string) (already bool) {
	gloss = clipBytes(gloss, 1800)
	if !surfaceOK(lemma) || gloss == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.Words[lemma]; ok {
		return true
	}
	if len(s.Words) >= maxSavedWords {
		return false
	}
	next := s.copy()
	next.Words[lemma] = savedWord{Lemma: lemma, Gloss: gloss, At: time.Now().UTC().Format(time.RFC3339)}
	s.commitLocked(next)
	return false
}

// setMastered marks a saved word as mastered or back as learning. It returns
// false when the word is not saved or the change cannot be persisted.
func (s *store) setMastered(lemma string, mastered bool) bool {
	if !surfaceOK(lemma) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	word, ok := s.Words[lemma]
	if !ok {
		return false
	}
	if word.Mastered == mastered {
		return true
	}
	next := s.copy()
	word.Mastered = mastered
	next.Words[lemma] = word
	return s.commitLocked(next)
}

// remove forgets lemma. missing is true when it was not saved.
func (s *store) remove(lemma string) (missing bool) {
	if !surfaceOK(lemma) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.Words[lemma]; !ok {
		return true
	}
	next := s.copy()
	delete(next.Words, lemma)
	if !s.commitLocked(next) {
		return false
	}
	return false
}

func (s *store) translation(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	text, ok := s.Translations[key]
	return text, ok && text != ""
}

func (s *store) rememberTranslation(key, text string) {
	text = clipBytes(text, 1800)
	if key == "" || text == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Translations[key] == text {
		return
	}
	next := s.copy()
	if next.Translations == nil {
		next.Translations = map[string]string{}
	}
	if _, exists := next.Translations[key]; !exists && len(next.Translations) >= maxCachedTranslations {
		keys := make([]string, 0, len(next.Translations))
		for k := range next.Translations {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			delete(next.Translations, k)
			if len(next.Translations) < maxCachedTranslations {
				break
			}
		}
	}
	next.Translations[key] = text
	s.commitLocked(next)
}

// flush writes the current in-memory state. Mutators use commitLocked so a
// failed write rolls memory back; flush remains for direct callers.
func (s *store) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeStateLocked(s.readingState); err != nil {
		s.logf("state: %s", redactStorePath(err.Error(), s.path))
	}
}

func (s *store) pathDir() string {
	if s.path == "" {
		return ""
	}
	return filepath.Dir(s.path)
}
