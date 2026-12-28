package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func leaksHostPath(text string, paths ...string) bool {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if strings.Contains(text, p) || strings.Contains(text, strings.ReplaceAll(p, `\`, `\\`)) {
			return true
		}
	}
	return false
}

func alphaLemma(i int) string {
	var b [5]byte
	for k := 4; k >= 0; k-- {
		b[k] = byte('a' + i%26)
		i /= 26
	}
	return string(b[:])
}

func TestLegacyReadingJSONWithoutCustomTextOrMastered(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"mode":"vocabulary","more":true,"words":{"harbor":{"lemma":"harbor","gloss":"n. 海港","saved_at":"2024-06-01T00:00:00Z"},"lantern":{"lemma":"lantern","gloss":"n. 灯笼","saved_at":"2024-06-02T00:00:00Z"}}}`
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openStore(dir, func(string, ...any) {})
	snap := s.snapshot()
	if snap.Mode != modeVocabulary || !snap.More || snap.CustomText != "" {
		t.Fatalf("legacy state: %+v", snap)
	}
	if len(snap.Words) != 2 || snap.Words["harbor"].Mastered || snap.Words["lantern"].Mastered {
		t.Fatalf("legacy words: %+v", snap.Words)
	}

	a := newApp(t.Logf)
	a.tr = &staticTranslator{text: "译"}
	a.store = openStore(dir, t.Logf)
	v, err := a.render(context.Background(), uiReq("", "zh-Hans", 6, nil, pageState{}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v)
	text := viewText(v)
	for _, want := range []string{"A morning in the harbor", "收起新增的一段", "释义来自 ECDICT", "已记下 2", "学习中"} {
		if !strings.Contains(text, want) {
			t.Fatalf("legacy page missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "恢复示例短文") {
		t.Fatalf("legacy page claimed a custom passage:\n%s", text)
	}
}

func TestNormalizeClampsOversizedState(t *testing.T) {
	words := make(map[string]savedWord, maxSavedWords+13)
	for i := range maxSavedWords + 10 {
		lemma := alphaLemma(i)
		words[lemma] = savedWord{Lemma: lemma, Gloss: "g", At: "2026-01-01T00:00:00Z", Mastered: i%2 == 0}
	}
	words["bad1"] = savedWord{Lemma: "other", Gloss: "x"}
	words["bad 2"] = savedWord{Lemma: "bad 2", Gloss: "x"}
	words["emptygloss"] = savedWord{Lemma: "emptygloss", Gloss: ""}

	translations := make(map[string]string, maxCachedTranslations+12)
	for i := range maxCachedTranslations + 10 {
		translations[fmt.Sprintf("k%03d", i)] = "v"
	}
	translations[""] = "v"
	translations["empty"] = ""

	raw, err := json.Marshal(readingState{
		Mode:         modeVocabulary,
		CustomText:   strings.Repeat("word ", 2000) + "\u202e\x00",
		Words:        words,
		Translations: translations,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, stateFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	snap := openStore(dir, func(string, ...any) {}).snapshot()
	if len(snap.Words) != maxSavedWords {
		t.Fatalf("words = %d, want %d", len(snap.Words), maxSavedWords)
	}
	if snap.Words[alphaLemma(0)].Mastered != true || snap.Words[alphaLemma(1)].Mastered != false {
		t.Fatalf("mastered flag lost in normalize: %+v", snap.Words[alphaLemma(0)])
	}
	if _, ok := snap.Words["bad1"]; ok {
		t.Fatal("mismatched lemma kept")
	}
	if _, ok := snap.Words["emptygloss"]; ok {
		t.Fatal("empty gloss kept")
	}
	if len(snap.Translations) != maxCachedTranslations {
		t.Fatalf("translations = %d, want %d", len(snap.Translations), maxCachedTranslations)
	}
	if _, ok := snap.Translations[""]; ok {
		t.Fatal("empty translation key kept")
	}
	if _, ok := snap.Translations["empty"]; ok {
		t.Fatal("empty translation value kept")
	}
	clean, _ := cleanCustomText(strings.Repeat("word ", 2000) + "\u202e\x00")
	want := strings.TrimSpace(clipRunes(clean, maxCustomTextRunes))
	if snap.CustomText != want {
		t.Fatalf("custom text: got %d runes, want %d", utf8.RuneCountInString(snap.CustomText), utf8.RuneCountInString(want))
	}
	if utf8.RuneCountInString(snap.CustomText) > maxCustomTextRunes {
		t.Fatalf("custom text exceeds cap: %d", utf8.RuneCountInString(snap.CustomText))
	}
	for _, bad := range []string{"\u202e", "\x00"} {
		if strings.Contains(snap.CustomText, bad) {
			t.Fatalf("normalized custom text kept %q", bad)
		}
	}
}

func TestStateReadRejectsOversizedFileAndSymlink(t *testing.T) {
	t.Run("oversized file moved aside", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, stateFile)
		if err := os.WriteFile(path, []byte(`{"mode":"vocabulary","words":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, maxStateBytes+1); err != nil {
			t.Fatal(err)
		}
		var logs []string
		s := openStore(dir, testLogger(&logs))
		if snap := s.snapshot(); snap.Mode != modeTranslation || len(snap.Words) != 0 || snap.CustomText != "" {
			t.Fatalf("oversized file was loaded: %+v", snap)
		}
		info, err := os.Stat(path + ".corrupt")
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() != maxStateBytes+1 {
			t.Fatalf("moved file size = %d, want %d", info.Size(), maxStateBytes+1)
		}
		for _, line := range logs {
			if leaksHostPath(line, dir) {
				t.Fatalf("log leaked host path: %q", line)
			}
		}
	})

	t.Run("symlink is not followed", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		dir := t.TempDir()
		targetDir := t.TempDir()
		target := filepath.Join(targetDir, "target.json")
		payload := `{"mode":"vocabulary","words":{"lantern":{"lemma":"lantern","gloss":"n. 灯笼","saved_at":"2026-01-01T00:00:00Z"}}}`
		if err := os.WriteFile(target, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, stateFile)
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		var logs []string
		s := openStore(dir, testLogger(&logs))
		if snap := s.snapshot(); snap.Mode != modeTranslation || len(snap.Words) != 0 {
			t.Fatalf("symlink target was loaded: %+v", snap)
		}
		if info, err := os.Lstat(path + ".corrupt"); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink not moved aside as a link: %v %v", info, err)
		}
		after, err := os.ReadFile(target)
		if err != nil || string(after) != payload {
			t.Fatalf("symlink target changed: %q %v", after, err)
		}
		for _, line := range logs {
			if leaksHostPath(line, dir, targetDir) {
				t.Fatalf("log leaked host path: %q", line)
			}
		}
	})
}

func bigGlossWords(n int) map[string]savedWord {
	words := make(map[string]savedWord, n)
	for i := range n {
		lemma := alphaLemma(i)
		words[lemma] = savedWord{Lemma: lemma, Gloss: strings.Repeat("g", 1800), At: "2026-01-01T00:00:00Z"}
	}
	return words
}

func TestStateCapacitySymmetricLimits(t *testing.T) {
	t.Run("saved word cap refuses new words", func(t *testing.T) {
		s := openStore("", func(string, ...any) {})
		words := make(map[string]savedWord, maxSavedWords)
		for i := range maxSavedWords {
			lemma := alphaLemma(i)
			words[lemma] = savedWord{Lemma: lemma, Gloss: "g", At: "2026-01-01T00:00:00Z"}
		}
		s.readingState = readingState{Mode: modeTranslation, Words: words}
		s.save("zzzzz", "gloss")
		if len(s.snapshot().Words) != maxSavedWords {
			t.Fatalf("words = %d, want %d", len(s.snapshot().Words), maxSavedWords)
		}
		if _, ok := s.snapshot().Words["zzzzz"]; ok {
			t.Fatal("word beyond the cap was saved")
		}
	})

	t.Run("read refuses state whose canonical encoding exceeds the byte cap", func(t *testing.T) {
		var raw []byte
		var words map[string]savedWord
		for n := 4200; ; n += 20 {
			words = bigGlossWords(n)
			encoded, err := json.Marshal(readingState{Mode: modeVocabulary, Words: words})
			if err != nil {
				t.Fatal(err)
			}
			if len(encoded) > maxStateBytes {
				t.Fatalf("no state fits below the raw cap near n=%d", n)
			}
			if _, err := marshalState(normalize(readingState{Mode: modeVocabulary, Words: words})); err != nil {
				raw = encoded
				break
			}
			if n > 5000 {
				t.Skip("no compact state exceeds the canonical cap within maxSavedWords")
			}
		}
		dir := t.TempDir()
		path := filepath.Join(dir, stateFile)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		var logs []string
		s := openStore(dir, testLogger(&logs))
		if snap := s.snapshot(); snap.Mode != modeTranslation || len(snap.Words) != 0 {
			t.Fatalf("state that cannot be written back was loaded: %d words", len(snap.Words))
		}
		if _, err := os.Stat(path + ".corrupt"); err != nil {
			t.Fatalf("unwritable-size state was not moved aside: %v", err)
		}
		for _, line := range logs {
			if leaksHostPath(line, dir) {
				t.Fatalf("log leaked host path: %q", line)
			}
		}
	})
}

func TestStateWriteCapacityRollback(t *testing.T) {
	t.Run("oversized in-memory state refuses every write", func(t *testing.T) {
		var logs []string
		s := openStore("", testLogger(&logs))
		words := bigGlossWords(4500)
		s.readingState = readingState{Mode: modeTranslation, Words: words, Translations: map[string]string{}}
		before := s.snapshot()

		if s.save("zzzzz", "gloss") {
			t.Fatal("save reported success")
		}
		if _, ok := s.snapshot().Words["zzzzz"]; ok {
			t.Fatal("oversized save was kept in memory")
		}
		first := alphaLemma(0)
		if s.setMastered(first, true) {
			t.Fatal("setMastered reported success")
		}
		if s.snapshot().Words[first].Mastered {
			t.Fatal("oversized setMastered was kept in memory")
		}
		if s.remove(first); true {
			if _, ok := s.snapshot().Words[first]; !ok {
				t.Fatal("oversized remove was kept in memory")
			}
		}
		if s.setCustomText("A short passage.") {
			t.Fatal("setCustomText reported success")
		}
		if s.snapshot().CustomText != "" {
			t.Fatal("oversized custom text was kept in memory")
		}
		if s.toggleMore() {
			t.Fatal("toggleMore changed state on a refused write")
		}
		s.setMode(modeVocabulary)
		if s.snapshot().Mode != modeTranslation {
			t.Fatal("setMode changed state on a refused write")
		}
		s.rememberTranslation("zh-CN\nhello", "你好")
		if _, ok := s.translation("zh-CN\nhello"); ok {
			t.Fatal("rememberTranslation kept an entry on a refused write")
		}
		after := s.snapshot()
		if !reflect.DeepEqual(before, after) {
			t.Fatal("refused writes changed the in-memory state")
		}
	})

	t.Run("failed write rolls back memory and keeps the file", func(t *testing.T) {
		dir := t.TempDir()
		var logs []string
		s := openStore(dir, testLogger(&logs))
		s.save("lantern", "灯笼")
		orig, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		s.path = filepath.Join(dir, "missing", stateFile)

		s.save("compass", "指南针")
		if _, ok := s.snapshot().Words["compass"]; ok {
			t.Fatal("failed save stayed in memory")
		}
		if s.setMastered("lantern", true) {
			t.Fatal("failed setMastered reported success")
		}
		if s.snapshot().Words["lantern"].Mastered {
			t.Fatal("failed setMastered stayed in memory")
		}
		s.remove("lantern")
		if _, ok := s.snapshot().Words["lantern"]; !ok {
			t.Fatal("failed remove dropped the word from memory")
		}
		if s.setCustomText("A valid custom passage.") {
			t.Fatal("failed setCustomText reported success")
		}
		if s.snapshot().CustomText != "" {
			t.Fatal("failed setCustomText stayed in memory")
		}
		if s.toggleMore() {
			t.Fatal("failed toggleMore changed state")
		}
		s.setMode(modeVocabulary)
		if s.snapshot().Mode != modeTranslation {
			t.Fatal("failed setMode changed state")
		}
		s.rememberTranslation("zh-CN\nhello", "你好")
		if _, ok := s.translation("zh-CN\nhello"); ok {
			t.Fatal("failed rememberTranslation kept a cache entry")
		}
		after, err := os.ReadFile(filepath.Join(dir, stateFile))
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(orig) {
			t.Fatalf("existing reading.json changed after failed writes")
		}
		for _, line := range logs {
			if leaksHostPath(line, dir) {
				t.Fatalf("log leaked host path: %q", line)
			}
		}
	})

	t.Run("read-only directory preserves file", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs directory permissions and a non-root user")
		}
		dir := t.TempDir()
		var logs []string
		s := openStore(dir, testLogger(&logs))
		s.save("lantern", "灯笼")
		orig, err := os.ReadFile(s.path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		s.save("compass", "指南针")
		if _, ok := s.snapshot().Words["compass"]; ok {
			t.Fatal("save succeeded in a read-only directory")
		}
		if s.setMastered("lantern", true) {
			t.Fatal("setMastered succeeded in a read-only directory")
		}
		if s.snapshot().Words["lantern"].Mastered {
			t.Fatal("setMastered kept memory state in a read-only directory")
		}
		s.remove("lantern")
		if _, ok := s.snapshot().Words["lantern"]; !ok {
			t.Fatal("remove succeeded in a read-only directory")
		}
		after, err := os.ReadFile(filepath.Join(dir, stateFile))
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(orig) {
			t.Fatal("existing reading.json changed in a read-only directory")
		}
		assertNoAtomicTempFiles(t, dir)
		for _, line := range logs {
			if leaksHostPath(line, dir) {
				t.Fatalf("log leaked host path: %q", line)
			}
		}
	})
}

func TestStoreDataDirUnavailableRollsBackAndRedacts(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent-file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "data")
	var logs []string
	s := openStore(dir, testLogger(&logs))
	if s.path != "" {
		t.Fatalf("unexpected path %q", s.path)
	}
	if s.save("lantern", "灯笼") {
		t.Fatal("save reported already on a store with no data directory")
	}
	if len(s.snapshot().Words) != 0 {
		t.Fatalf("save kept a word without persistence: %+v", s.snapshot().Words)
	}
	s.setMode(modeVocabulary)
	if s.snapshot().Mode != modeTranslation {
		t.Fatal("setMode changed state without persistence")
	}
	if s.setCustomText("A custom passage.") {
		t.Fatal("setCustomText succeeded without persistence")
	}
	if s.snapshot().CustomText != "" {
		t.Fatal("setCustomText kept memory state without persistence")
	}
	if len(logs) == 0 {
		t.Fatal("data directory failure was not logged")
	}
	for _, line := range logs {
		if strings.Contains(line, parent) || strings.Contains(line, t.TempDir()) {
			t.Fatalf("log leaked host path: %q", line)
		}
	}
	// The in-memory store used by tests and preview still works without a path.
	mem := openStore("", func(string, ...any) {})
	if !mem.setCustomText("Memory only.") || mem.snapshot().CustomText != "Memory only." {
		t.Fatal("in-memory store did not keep custom text")
	}
}

func TestSecondCorruptFilePreservesFirstBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, stateFile)
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	openStore(dir, func(string, ...any) {})
	first, err := os.ReadFile(path + ".corrupt")
	if err != nil || string(first) != "{" {
		t.Fatalf("first backup: %q %v", first, err)
	}
	if err := os.WriteFile(path, []byte("["), 0o600); err != nil {
		t.Fatal(err)
	}
	openStore(dir, func(string, ...any) {})
	first, err = os.ReadFile(path + ".corrupt")
	if err != nil || string(first) != "{" {
		t.Fatalf("first backup was overwritten: %q %v", first, err)
	}
	second, err := os.ReadFile(path + ".corrupt.1")
	if err != nil || string(second) != "[" {
		t.Fatalf("second backup: %q %v", second, err)
	}
}

func TestStoreErrorsRedactHostPaths(t *testing.T) {
	t.Run("corrupt file log", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		var logs []string
		openStore(dir, testLogger(&logs))
		if len(logs) == 0 {
			t.Fatal("corrupt file was not logged")
		}
		for _, line := range logs {
			if leaksHostPath(line, dir) {
				t.Fatalf("log leaked host path: %q", line)
			}
			if !strings.Contains(line, stateFile) {
				t.Fatalf("log does not name the state file: %q", line)
			}
		}
	})

	t.Run("page notice on failed write has no path", func(t *testing.T) {
		dir := t.TempDir()
		a := newApp(t.Logf)
		a.tr = &staticTranslator{text: "译"}
		a.store = openStore(dir, t.Logf)
		a.store.path = filepath.Join(dir, "missing", stateFile)
		res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": "A valid passage."}, pageState{})
		text := viewText(res.View)
		if !strings.Contains(text, textsFor("zh-Hans").noticeSaveFailed) {
			t.Fatalf("failed save notice missing:\n%s", text)
		}
		if leaksHostPath(text, dir) || strings.Contains(text, "missing") {
			t.Fatalf("view leaked a host path:\n%s", text)
		}
	})

	t.Run("save action reports write failure", func(t *testing.T) {
		dir := t.TempDir()
		a := newApp(t.Logf)
		a.tr = &staticTranslator{text: "译"}
		a.store = openStore(dir, t.Logf)
		a.store.setMode(modeVocabulary)
		a.store.path = filepath.Join(dir, "missing", stateFile)
		res := doAction(t, a, "save:compass", "zh-Hans", 6, nil, pageState{})
		if _, ok := a.store.snapshot().Words["compass"]; ok {
			t.Fatal("failed save action kept the word")
		}
		st := stateFromView(t, res.View)
		if st.Word != "compass" || st.Notice != noticeSaveFailed {
			t.Fatalf("failed save state: %+v", st)
		}
		if !strings.Contains(viewText(res.View), textsFor("zh-Hans").noticeSaveFailed) {
			t.Fatalf("failed save notice missing:\n%s", viewText(res.View))
		}
	})

	t.Run("custom save failure closes stale word and shows notice", func(t *testing.T) {
		dir := t.TempDir()
		a := newApp(t.Logf)
		a.tr = &staticTranslator{text: "译"}
		a.store = openStore(dir, t.Logf)
		a.store.save("lantern", "灯笼")
		a.store.path = filepath.Join(dir, "missing", stateFile)
		res := doAction(t, a, "set-custom", "zh-Hans", 6, map[string]string{"custom_text": "A valid passage."}, pageState{Word: "lantern"})
		st := stateFromView(t, res.View)
		if st.Word != "" || st.Notice != noticeSaveFailed {
			t.Fatalf("failed custom save state: %+v", st)
		}
		if !strings.Contains(viewText(res.View), textsFor("zh-Hans").noticeSaveFailed) {
			t.Fatalf("failed custom save notice missing:\n%s", viewText(res.View))
		}
	})
}

func TestConcurrentVocabularyActionsNoRace(t *testing.T) {
	dir := t.TempDir()
	a := newApp(func(string, ...any) {})
	a.tr = concurrentTranslator{}
	a.store = openStore(dir, func(string, ...any) {})
	for _, w := range []string{"lantern", "compass", "umbrella", "saddle"} {
		a.store.save(w, "gloss")
	}
	ctx := context.Background()
	words := []string{"lantern", "compass", "umbrella", "saddle", "velvet", "whistle"}
	ops := []string{"mastered", "learning", "remove", "save", "saved", "filter", "search", "csv", "mode", "more", "set-custom", "reset-custom", "render"}
	filters := []string{filterAll, filterLearning, filterMastered}
	locales := []string{"zh-Hans", "en", "ja"}
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := range 8 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := range 25 {
				op := ops[(g+i)%len(ops)]
				w := words[(g*3+i)%len(words)]
				var view *wire.View
				var err error
				switch op {
				case "mastered", "learning", "remove", "save", "saved":
					action := op
					if op != "saved" {
						action = op + ":" + w
					} else {
						action = "saved:" + w
					}
					res, aerr := a.action(ctx, uiReq(action, locales[g%len(locales)], 6, nil, pageState{Word: w}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "filter":
					res, aerr := a.action(ctx, uiReq("filter", locales[g%len(locales)], 6, map[string]string{"vocab_filter": filters[i%len(filters)]}, pageState{}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "search":
					res, aerr := a.action(ctx, uiReq("search", locales[g%len(locales)], 6, map[string]string{"vocab_q": "lan\u202etern"}, pageState{}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "csv":
					res, aerr := a.action(ctx, uiReq("csv", locales[g%len(locales)], 6, nil, pageState{}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "mode":
					m := modeVocabulary
					if i%2 == 0 {
						m = modeTranslation
					}
					res, aerr := a.action(ctx, uiReq("mode", locales[g%len(locales)], 6, map[string]string{"mode": m}, pageState{}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "more":
					res, aerr := a.action(ctx, uiReq("more", locales[g%len(locales)], 6, nil, pageState{}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "set-custom":
					res, aerr := a.action(ctx, uiReq("set-custom", locales[g%len(locales)], 6, map[string]string{"custom_text": fmt.Sprintf("The resilient merchant %d carried a lantern.", i)}, pageState{}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "reset-custom":
					res, aerr := a.action(ctx, uiReq("reset-custom", locales[g%len(locales)], 6, nil, pageState{}))
					err = aerr
					if res != nil {
						view = res.View
					}
				case "render":
					view, err = a.render(ctx, uiReq("", locales[g%len(locales)], 6, nil, pageState{Word: w, Filter: filters[i%len(filters)], Query: "a", ShowCSV: true}))
				}
				if err != nil {
					errCh <- err
					return
				}
				if view != nil {
					if err := wire.CheckView(view); err != nil {
						errCh <- err
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	snap := a.store.snapshot()
	if len(snap.Words) > maxSavedWords || len(snap.Translations) > maxCachedTranslations || utf8.RuneCountInString(snap.CustomText) > maxCustomTextRunes {
		t.Fatalf("invariants broken after concurrent actions: words %d translations %d custom %d",
			len(snap.Words), len(snap.Translations), utf8.RuneCountInString(snap.CustomText))
	}
	final, err := a.render(ctx, uiReq("", "zh-Hans", 6, nil, pageState{ShowCSV: true}))
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, final)
	reopened := openStore(dir, func(string, ...any) {})
	if !reflect.DeepEqual(reopened.snapshot().Words, snap.Words) {
		t.Fatalf("persisted words differ from memory after concurrent actions")
	}
}
