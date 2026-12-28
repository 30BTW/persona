package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

type coverageCounters struct {
	counts map[string]int
}

func (c *coverageCounters) hit(name string) { c.counts[name]++ }

func TestSeededStateMachineInvariants(t *testing.T) {
	pool := candidateLemmas(t, 10)
	validCustom := []string{
		"The resilient merchant carried a lantern.\n\nA second compass rested near the saddle.",
		"Line one about an umbrella.\nLine two about velvet and granite.",
		strings.Repeat("The resilient merchant carried a lantern. ", 200),
	}
	customInputs := []string{
		"",
		"   \n\t\u202e ",
		strings.Repeat("a", maxCustomTextRunes+1),
		validCustom[0],
		validCustom[1],
		validCustom[2],
		"\u202eThe umbrella\u200b is here.\x00",
	}
	queries := []string{"", "lan", "LANTERN", "指南", "lan\u202etern\x00", strings.Repeat("q", 150), "zzzz"}
	filters := []string{filterAll, filterLearning, filterMastered}
	locales := []string{"zh-Hans", "en", "ja"}

	required := []string{
		"mode_translation", "mode_vocabulary",
		"custom_set", "custom_rejected_empty", "custom_rejected_long", "custom_reset",
		"word_saved", "word_save_duplicate", "mastered_on", "mastered_off",
		"word_removed", "word_removed_missing", "word_opened_saved",
		"filter_all", "filter_learning", "filter_mastered",
		"query_set", "query_cleared", "csv_shown", "csv_hidden",
		"more_on", "more_off", "render_checked", "restart_checked", "view_checkview",
	}

	cov := &coverageCounters{counts: map[string]int{}}
	ctx := context.Background()
	for seed := 1; seed <= 20; seed++ {
		dir := t.TempDir()
		a := newApp(func(string, ...any) {})
		a.tr = &staticTranslator{text: "translated"}
		a.store = openStore(dir, func(string, ...any) {})
		st := pageState{Filter: filterAll}
		for step := range 70 {
			occurrence := step / 14
			op := (seed + step) % 14
			var view *wire.View
			var err error

			switch op {
			case 0:
				m := modeTranslation
				if (seed+occurrence)%2 == 0 {
					m = modeVocabulary
				}
				res, aerr := a.action(ctx, uiReq("mode", locales[(seed+occurrence)%3], 6, map[string]string{"mode": m}, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					if a.store.snapshot().Mode != m {
						t.Fatalf("seed %d step %d: mode = %q, want %q", seed, step, a.store.snapshot().Mode, m)
					}
					if got := stateFromView(t, view); got.Word != "" {
						t.Fatalf("seed %d step %d: mode switch kept word %q", seed, step, got.Word)
					}
					cov.hit("mode_" + m)
				}
			case 1:
				input := customInputs[(seed+occurrence)%len(customInputs)]
				before := a.store.snapshot().CustomText
				res, aerr := a.action(ctx, uiReq("set-custom", locales[(seed+occurrence)%3], 6, map[string]string{"custom_text": input}, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					cleaned, status := cleanCustomText(input)
					got := stateFromView(t, view)
					switch status {
					case customTextEmpty:
						cov.hit("custom_rejected_empty")
						if a.store.snapshot().CustomText != before || got.Notice != noticeCustomEmpty {
							t.Fatalf("seed %d step %d: empty custom input changed state or notice: %q", seed, step, got.Notice)
						}
					case customTextTooLong:
						cov.hit("custom_rejected_long")
						if a.store.snapshot().CustomText != before || got.Notice != noticeCustomTooLong {
							t.Fatalf("seed %d step %d: too-long custom input changed state or notice: %q", seed, step, got.Notice)
						}
					default:
						cov.hit("custom_set")
						if a.store.snapshot().CustomText != cleaned || got.Notice != "" || got.Word != "" {
							t.Fatalf("seed %d step %d: custom set mismatch: %q notice %q word %q", seed, step, a.store.snapshot().CustomText, got.Notice, got.Word)
						}
					}
				}
			case 2:
				if a.store.snapshot().CustomText != "" {
					cov.hit("custom_reset")
				}
				res, aerr := a.action(ctx, uiReq("reset-custom", locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil && a.store.snapshot().CustomText != "" {
					t.Fatalf("seed %d step %d: reset left custom text", seed, step)
				}
			case 3:
				savedNow := sortedWords(a.store.snapshot().Words)
				w := pool[(seed*3+occurrence)%len(pool)]
				if len(savedNow) > 0 && (seed+occurrence)%2 == 0 {
					w = savedNow[(seed+occurrence)%len(savedNow)].Lemma
				}
				existed := a.store.snapshot().Words[w].Lemma == w
				res, aerr := a.action(ctx, uiReq("save:"+w, locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					if existed {
						cov.hit("word_save_duplicate")
					} else {
						cov.hit("word_saved")
					}
					if a.store.snapshot().Words[w].Lemma != w {
						t.Fatalf("seed %d step %d: save %q did not persist", seed, step, w)
					}
					if got := stateFromView(t, view); got.Word != w {
						t.Fatalf("seed %d step %d: save state word = %q, want %q", seed, step, got.Word, w)
					}
				}
			case 4:
				savedNow := sortedWords(a.store.snapshot().Words)
				w := pool[(seed*5+occurrence)%len(pool)]
				if len(savedNow) > 0 {
					w = savedNow[(seed+occurrence)%len(savedNow)].Lemma
				}
				before, had := a.store.snapshot().Words[w]
				want := (seed+occurrence)%2 == 0
				if had {
					want = !before.Mastered
				}
				action := "learning:" + w
				if want {
					action = "mastered:" + w
				}
				res, aerr := a.action(ctx, uiReq(action, locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil && had {
					after := a.store.snapshot().Words[w]
					if want && !before.Mastered && after.Mastered {
						cov.hit("mastered_on")
					}
					if !want && before.Mastered && !after.Mastered {
						cov.hit("mastered_off")
					}
					if got := stateFromView(t, view); got.Word != w {
						t.Fatalf("seed %d step %d: mastered toggle state word = %q, want %q", seed, step, got.Word, w)
					}
				}
			case 5:
				w := pool[(seed*7+occurrence)%len(pool)]
				existed := a.store.snapshot().Words[w].Lemma == w
				res, aerr := a.action(ctx, uiReq("remove:"+w, locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					if existed {
						cov.hit("word_removed")
					} else {
						cov.hit("word_removed_missing")
					}
					if _, still := a.store.snapshot().Words[w]; still {
						t.Fatalf("seed %d step %d: remove %q left it saved", seed, step, w)
					}
					if got := stateFromView(t, view); got.Word != "" {
						t.Fatalf("seed %d step %d: remove state word = %q", seed, step, got.Word)
					}
				}
			case 6:
				w := pool[(seed*11+occurrence)%len(pool)]
				saved := a.store.snapshot().Words[w].Lemma == w
				res, aerr := a.action(ctx, uiReq("saved:"+w, locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil && saved {
					cov.hit("word_opened_saved")
					if got := stateFromView(t, view); got.Word != w {
						t.Fatalf("seed %d step %d: saved action word = %q, want %q", seed, step, got.Word, w)
					}
				}
			case 7:
				res, aerr := a.action(ctx, uiReq("close", locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					if got := stateFromView(t, view); got.Word != "" {
						t.Fatalf("seed %d step %d: close kept word %q", seed, step, got.Word)
					}
				}
			case 8:
				f := filters[(seed+occurrence)%len(filters)]
				res, aerr := a.action(ctx, uiReq("filter", locales[(seed+occurrence)%3], 6, map[string]string{"vocab_filter": f}, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					if got := stateFromView(t, view); got.Filter != f {
						t.Fatalf("seed %d step %d: filter = %q, want %q", seed, step, got.Filter, f)
					}
					cov.hit("filter_" + f)
				}
			case 9:
				q := queries[(seed+occurrence)%len(queries)]
				res, aerr := a.action(ctx, uiReq("search", locales[(seed+occurrence)%3], 6, map[string]string{"vocab_q": q}, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					got := stateFromView(t, view)
					if want := sanitizeSearchQuery(q); got.Query != want {
						t.Fatalf("seed %d step %d: query = %q, want %q", seed, step, got.Query, want)
					}
					if utf8.RuneCountInString(got.Query) > maxSearchRunes {
						t.Fatalf("seed %d step %d: query too long: %d", seed, step, utf8.RuneCountInString(got.Query))
					}
					cov.hit("query_set")
				}
			case 10:
				res, aerr := a.action(ctx, uiReq("clear-search", locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					if got := stateFromView(t, view); got.Query != "" {
						t.Fatalf("seed %d step %d: clear-search left query %q", seed, step, got.Query)
					}
					cov.hit("query_cleared")
				}
			case 11:
				before := st.ShowCSV
				res, aerr := a.action(ctx, uiReq("csv", locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					got := stateFromView(t, view)
					if got.ShowCSV == before {
						t.Fatalf("seed %d step %d: csv toggle did not change", seed, step)
					}
					if got.ShowCSV {
						cov.hit("csv_shown")
					} else {
						cov.hit("csv_hidden")
					}
				}
			case 12:
				before := a.store.snapshot().More
				res, aerr := a.action(ctx, uiReq("more", locales[(seed+occurrence)%3], 6, nil, st))
				err = aerr
				if res != nil {
					view = res.View
				}
				if aerr == nil {
					if a.store.snapshot().More == before {
						t.Fatalf("seed %d step %d: more toggle did not change", seed, step)
					}
					if a.store.snapshot().More {
						cov.hit("more_on")
					} else {
						cov.hit("more_off")
					}
				}
			case 13:
				if (seed+occurrence)%2 == 0 {
					view, err = a.render(ctx, uiReq("", locales[(seed+occurrence)%3], 6, nil, st))
					if err == nil {
						got := stateFromView(t, view)
						if got.Word != st.Word || got.Filter != st.Filter || got.Query != st.Query || got.ShowCSV != st.ShowCSV || got.Notice != "" {
							t.Fatalf("seed %d step %d: render lost page state: got %+v want %+v", seed, step, got, st)
						}
						cov.hit("render_checked")
					}
				} else {
					before := a.store.snapshot()
					reopened := openStore(dir, func(string, ...any) {})
					after := reopened.snapshot()
					if before.Mode != after.Mode || before.More != after.More || before.CustomText != after.CustomText ||
						!reflect.DeepEqual(before.Words, after.Words) || !reflect.DeepEqual(before.Translations, after.Translations) {
						t.Fatalf("seed %d step %d: restart mismatch\nbefore=%+v\nafter=%+v", seed, step, before, after)
					}
					a.store = reopened
					cov.hit("restart_checked")
					view, err = a.render(ctx, uiReq("", locales[(seed+occurrence)%3], 6, nil, st))
				}
			}
			if err != nil {
				t.Fatalf("seed %d step %d op %d: %v", seed, step, op, err)
			}
			if view == nil {
				t.Fatalf("seed %d step %d op %d: no view", seed, step, op)
			}
			if err := wire.CheckView(view); err != nil {
				t.Fatalf("seed %d step %d op %d: CheckView: %v", seed, step, op, err)
			}
			checkView(t, view)
			cov.hit("view_checkview")
			st = stateFromView(t, view)

			snap := a.store.snapshot()
			if n := utf8.RuneCountInString(snap.CustomText); n > maxCustomTextRunes {
				t.Fatalf("seed %d step %d: custom text %d runes", seed, step, n)
			}
			if snap.CustomText != "" {
				cleaned, status := cleanCustomText(snap.CustomText)
				if status != customTextOK || cleaned != snap.CustomText {
					t.Fatalf("seed %d step %d: stored custom text is not clean", seed, step)
				}
			}
			if len(snap.Words) > maxSavedWords || len(snap.Translations) > maxCachedTranslations {
				t.Fatalf("seed %d step %d: caps exceeded: words %d translations %d", seed, step, len(snap.Words), len(snap.Translations))
			}
			for lemma, w := range snap.Words {
				if !surfaceOK(lemma) || w.Lemma != lemma || w.Gloss == "" || len(w.Gloss) > 1800 {
					t.Fatalf("seed %d step %d: invalid saved word %q: %+v", seed, step, lemma, w)
				}
			}
			if !validFilter(st.Filter) || utf8.RuneCountInString(st.Query) > maxSearchRunes || (st.Notice != "" && !knownNotice(st.Notice)) {
				t.Fatalf("seed %d step %d: invalid page state %+v", seed, step, st)
			}
			if st.Word != "" && !surfaceOK(st.Word) {
				t.Fatalf("seed %d step %d: invalid state word %q", seed, step, st.Word)
			}
			if csv, cut := buildCSV(snap.Words); len(csv) > maxCSVBytes || (cut && len(csv) == 0) {
				t.Fatalf("seed %d step %d: csv bounds: len %d cut %v", seed, step, len(csv), cut)
			}
			if st.ShowCSV && len(snap.Words) > 0 {
				code := findComponent(view, func(c wire.Component) bool { return c.Type == wire.ComponentCode && c.Language == "csv" })
				wantCSV, _ := buildCSV(snap.Words)
				if code == nil || code.Text != wantCSV {
					t.Fatalf("seed %d step %d: shown CSV does not match saved words", seed, step)
				}
			}
			if len(snap.Words) > 0 {
				raw, rerr := os.ReadFile(filepath.Join(dir, stateFile))
				if rerr != nil {
					t.Fatalf("seed %d step %d: reading.json: %v", seed, step, rerr)
				}
				if len(raw) > maxStateBytes {
					t.Fatalf("seed %d step %d: reading.json is %d bytes", seed, step, len(raw))
				}
				var onDisk readingState
				if uerr := json.Unmarshal(raw, &onDisk); uerr != nil {
					t.Fatalf("seed %d step %d: reading.json invalid: %v", seed, step, uerr)
				}
				if onDisk.Mode != snap.Mode || onDisk.More != snap.More || onDisk.CustomText != snap.CustomText || !reflect.DeepEqual(onDisk.Words, snap.Words) {
					t.Fatalf("seed %d step %d: reading.json differs from memory", seed, step)
				}
			}
		}
	}

	missing := []string{}
	total := 0
	for _, name := range required {
		if cov.counts[name] == 0 {
			missing = append(missing, name)
		}
		total += cov.counts[name]
	}
	if len(missing) > 0 {
		t.Fatalf("state machine never exercised transitions: %s (coverage %v)", strings.Join(missing, ", "), cov.counts)
	}
	if total < 500 {
		t.Fatalf("state machine coverage total = %d, want >= 500", total)
	}
	t.Logf("state machine coverage: %v", cov.counts)
}
