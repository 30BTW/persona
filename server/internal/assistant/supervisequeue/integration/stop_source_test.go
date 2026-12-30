package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

func TestQueuedStopAndTwoReportsKeepTheirSources(t *testing.T) {
	orders := []string{"SQB", "SBQ", "QSB", "QBS", "BSQ", "BQS"}
	var baseline string
	for _, order := range orders {
		t.Run(order, func(t *testing.T) {
			scopeTest(t, func(t *testing.T, w *scopeWorld) {
				question := w.kept(stopAgent, "question", w.work.Add(time.Second))
				blocked := w.kept(scopeOther, "blocked", w.born.Add(-time.Millisecond))
				stopKey := w.work.Format(time.RFC3339Nano)
				w.raise(w.stopCopy(w.born), question.copy(), blocked.copy())
				w.busy(true)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				if sends := w.hub.snapshotSends(); len(sends) != 0 {
					t.Fatalf("sent while supervisor was busy: %+v", sends)
				}
				sig := w.noted()
				if sig.Key != stopKey || sig.Told == nil || sig.TakenBack {
					t.Fatalf("stop not acknowledged at queue admission: %+v", sig)
				}
				// Gathering uses sorted keys. Pin both the admitted batch and its handled mark to each order.
				// With S/B/Q, the last mark is the question. The stop must not disappear on drain just because
				// that question is already admitted: it is part of this message, not an earlier delivery.
				orderQueuedStopBatch(t, w, order, *sig.Told, map[byte]string{
					'S': stopKey, 'Q': question.at.Format(time.RFC3339Nano), 'B': blocked.at.Format(time.RFC3339Nano),
				})
				w.busy(false)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				sends := w.hub.snapshotSends()
				if len(sends) != 1 || sends[0].SessionID != rewoundChat {
					t.Fatalf("want one message to the supervisor, got %+v", sends)
				}
				text := sends[0].Text
				if baseline == "" {
					baseline = text
				} else if text != baseline {
					t.Errorf("order %s produced different message than first order:\ngot:\n%s\nwant:\n%s", order, text, baseline)
				}
				stop, count := stopBatchEntry(text, "signal=idle+report")
				report, reports := stopBatchEntry(text, "signal=report")
				if count != 1 || !strings.Contains(stop, "session_id="+stopAgent) || !strings.Contains(stop, stopReason) ||
					!strings.Contains(stop, question.words) || strings.Contains(stop, blocked.words) {
					t.Errorf("want the stop and question under their source, got:\n%s", text)
				}
				if reports != 1 || !strings.Contains(report, "session_id="+scopeOther) || !strings.Contains(report, blocked.words) ||
					strings.Contains(report, question.words) || strings.Contains(report, stopReason) {
					t.Errorf("want the other Agent's blocked report alone, got:\n%s", text)
				}
				if stop, n := stopBatchEntry(text, "signal=idle"); n != 0 {
					t.Errorf("unexpected second stop entry: %s", stop)
				}
				if after := w.noted(); after.Key != stopKey || after.Told == nil || !after.Told.Equal(*sig.Told) || after.TakenBack {
					t.Errorf("drain changed the stop receipt: before=%+v after=%+v", sig, after)
				}
				if n := queueLenFor(w.st, rewoundChat); n != 0 {
					t.Errorf("queue after delivery has %d messages", n)
				}
				checkStopBatchReceipts(t, w, sends[0].OnceID, stopKey, question, blocked)
			})
		})
	}
}

func TestQueuedStopAndTwoReportsSeparateReportsDeterministicAcrossAllOrders(t *testing.T) {
	// Exact #49067 scenario: both reports are outside worker's ended turn, so all three entries render separately.
	// Repeated runs and all 6 signal permutations must deliver the exact same message, with worker named on signal=idle.
	var runBaseline string
	for run := range 10 {
		scopeTest(t, func(t *testing.T, w *scopeWorld) {
			w.waiting(true, [2]string{stopAgent, "question"}, [2]string{scopeOther, "blocked"})
			w.busy(true)
			w.life(func(svc *assistant.Service) { w.passes(svc) })
			w.busy(false)
			w.life(func(svc *assistant.Service) { w.passes(svc) })

			sends := w.hub.snapshotSends()
			if len(sends) != 1 || sends[0].SessionID != rewoundChat {
				t.Fatalf("run %d: want one message to supervisor, got %+v", run, sends)
			}
			text := sends[0].Text
			if runBaseline == "" {
				runBaseline = text
			} else if text != runBaseline {
				t.Fatalf("run %d differed from run 0:\ngot:\n%s\nwant:\n%s", run, text, runBaseline)
			}
			idle, idleCount := stopBatchEntry(text, "signal=idle")
			if idleCount != 1 || !strings.Contains(idle, "session_id="+stopAgent) || !strings.Contains(idle, stopReason) || strings.Contains(idle, scopeOther) {
				t.Fatalf("run %d: want stop attributed to %s alone, got:\n%s", run, stopAgent, text)
			}
			if joined, n := stopBatchEntry(text, "signal=idle+report"); n != 0 {
				t.Fatalf("run %d: unexpected joined stop entry: %s", run, joined)
			}
		})
	}

	orders := []string{"SQB", "SBQ", "QSB", "QBS", "BSQ", "BQS"}
	for _, order := range orders {
		t.Run(order, func(t *testing.T) {
			scopeTest(t, func(t *testing.T, w *scopeWorld) {
				w.waiting(true, [2]string{stopAgent, "question"}, [2]string{scopeOther, "blocked"})
				question, blocked := w.said[0], w.said[1]
				stopKey := w.work.Format(time.RFC3339Nano)
				w.busy(true)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				sig := w.noted()
				orderQueuedStopBatch(t, w, order, *sig.Told, map[byte]string{
					'S': stopKey, 'Q': question.at.Format(time.RFC3339Nano), 'B': blocked.at.Format(time.RFC3339Nano),
				})
				w.busy(false)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				sends := w.hub.snapshotSends()
				if len(sends) != 1 || sends[0].SessionID != rewoundChat {
					t.Fatalf("want one message to supervisor, got %+v", sends)
				}
				if sends[0].Text != runBaseline {
					t.Errorf("order %s produced different message:\ngot:\n%s\nwant:\n%s", order, sends[0].Text, runBaseline)
				}
			})
		})
	}
}

func TestQueuedStopAndTwoReportsSurviveQueuedReplacement(t *testing.T) {
	orders := []string{"SQB", "SBQ", "QSB", "QBS", "BSQ", "BQS"}
	var baseline string
	for _, order := range orders {
		t.Run(order, func(t *testing.T) {
			scopeTest(t, func(t *testing.T, w *scopeWorld) {
				question := w.kept(stopAgent, "question", w.work.Add(time.Second))
				blocked := w.kept(scopeOther, "blocked", w.born.Add(-time.Millisecond))
				stopKey := w.work.Format(time.RFC3339Nano)
				w.raise(w.stopCopy(w.born), question.copy(), blocked.copy())
				w.busy(true)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				sig := w.noted()
				orderQueuedStopBatch(t, w, order, *sig.Told, map[byte]string{
					'S': stopKey, 'Q': question.at.Format(time.RFC3339Nano), 'B': blocked.at.Format(time.RFC3339Nano),
				})
				// While the supervisor is still busy, another signal arrives and replaces the queued digest.
				extra := w.kept(scopeOther, "progress", w.born.Add(time.Second))
				w.more(extra.copy())
				w.life(func(svc *assistant.Service) { w.passes(svc) })

				var relay struct {
					Queue map[string][]struct{ Text string }
				}
				if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil || len(relay.Queue[rewoundChat]) != 1 {
					t.Fatalf("want one replaced queued digest, got %+v (%v)", relay, err)
				}
				qText := relay.Queue[rewoundChat][0].Text
				for _, want := range []string{stopReason, question.words, blocked.words, extra.words} {
					if !strings.Contains(qText, want) {
						t.Errorf("queued replacement missing %q:\n%s", want, qText)
					}
				}
				if joined, n := stopBatchEntry(qText, "signal=idle+report"); n != 1 || !strings.Contains(joined, "session_id="+stopAgent) || !strings.Contains(joined, question.words) || strings.Contains(joined, blocked.words) {
					t.Errorf("queued replacement did not keep stop+question joined under %s:\n%s", stopAgent, qText)
				}

				w.busy(false)
				w.life(func(svc *assistant.Service) { w.passes(svc) })
				sends := w.hub.snapshotSends()
				if len(sends) != 1 || sends[0].SessionID != rewoundChat {
					t.Fatalf("want one delivered message, got %+v", sends)
				}
				text := sends[0].Text
				if baseline == "" {
					baseline = text
				} else if text != baseline {
					t.Errorf("order %s produced different delivered message:\ngot:\n%s\nwant:\n%s", order, text, baseline)
				}
				for _, want := range []string{stopReason, question.words, blocked.words, extra.words} {
					if !strings.Contains(text, want) {
						t.Errorf("delivered message missing %q:\n%s", want, text)
					}
				}
			})
		})
	}
}

func TestLegacyStopWithoutWorkEvidenceStaysSeparate(t *testing.T) {
	scopeTest(t, func(t *testing.T, _ *scopeWorld) {
		w := bareScopeWorld(t)
		w.work = w.born.Add(-time.Minute)
		stop := w.stopCopy(w.born)
		delete(stop, "Unfinished") // older pending copies predate the unfinished flag
		blocked := w.kept(scopeOther, "blocked", w.born.Add(-time.Second))
		w.raise(stop, blocked.copy())
		w.busy(true)
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if len(w.sentSince(0)) != 0 || queueLenFor(w.st, rewoundChat) != 1 {
			t.Fatal("expected just one queued message while the supervisor was busy")
		}
		w.busy(false)
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		sends := w.hub.snapshotSends()
		if len(sends) != 1 || sends[0].SessionID != rewoundChat {
			t.Fatalf("want one delivered message, got %+v", sends)
		}
		text := sends[0].Text
		idle, stops := stopBatchEntry(text, "signal=idle")
		report, reports := stopBatchEntry(text, "signal=report")
		if stops != 1 || !strings.Contains(idle, stopReason) || strings.Contains(idle, "session_id=") ||
			reports != 1 || !strings.Contains(report, "session_id="+scopeOther) || !strings.Contains(report, blocked.words) {
			t.Fatalf("want an unattributed stop beside the other Agent's report, got:\n%s", text)
		}
	})
}

func TestJudgedStopKeepsItsSourceOnceQueued(t *testing.T) {
	scopeTest(t, func(t *testing.T, w *scopeWorld) {
		var ledger struct {
			Since time.Time                 `json:"since"`
			Turns map[string]map[string]any `json:"turns"`
		}
		if err := json.Unmarshal(w.st.rawSetting(stopTurns), &ledger); err != nil {
			t.Fatal(err)
		}
		turn := ledger.Turns[stopTask]
		delete(turn, "signal")
		judged := turn["judged"].(map[string]any)
		judged["owed"] = true
		w.st.seedSetting(stopTurns, ledger)
		w.raise()
		w.busy(true)
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		var relay struct {
			Queue map[string][]struct{ Signals string }
		}
		if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil || len(relay.Queue[rewoundChat]) != 1 {
			t.Fatalf("judgment should queue one notice while the supervisor is busy: %+v (%v)", relay, err)
		}
		var signals []struct{ Machine, Session, Key string }
		if err := json.Unmarshal([]byte(relay.Queue[rewoundChat][0].Signals), &signals); err != nil || len(signals) != 1 {
			t.Fatalf("want one judged signal, got %+v (%v)", signals, err)
		}
		if g := signals[0]; g.Key != w.work.Format(time.RFC3339Nano) || g.Machine != turn["machine"] || g.Session != stopAgent {
			t.Errorf("the judged signal did not retain its source: %+v", g)
		}
		// The ledger advances to the other Agent's work before the queue is read again.
		judged["owed"], judged["work"] = false, w.born
		turn["work"], turn["session"] = w.born, scopeOther
		w.st.seedSetting(stopTurns, ledger)
		w.busy(false)
		w.life(func(svc *assistant.Service) { w.passes(svc) })
		if sends := w.hub.snapshotSends(); len(sends) != 1 || sends[0].SessionID != rewoundChat ||
			!strings.Contains(sends[0].Text, "session_id="+stopAgent) || !strings.Contains(sends[0].Text, stopReason) {
			t.Errorf("want the original Agent's stop after restart, got %+v", sends)
		}
	})
}

func TestNonUnfinishedJudgedStopsKeepSourceAndSiblingAcrossQueueing(t *testing.T) {
	ended := time.Unix(1, 0).UTC()
	cases := []struct {
		name       string
		check      map[string]any
		wantDetail string
	}{
		{
			name:       "waiting",
			check:      map[string]any{"verdict": "waiting", "reason": "waiting on external confirmation"},
			wantDetail: "waiting on external confirmation",
		},
		{
			name: "delivery_blocked",
			check: map[string]any{
				"verdict":  "undelivered",
				"reason":   "change is ready but waiting for release",
				"delivery": map[string]any{"state": "pr", "gate": "review", "at": ended},
			},
			wantDetail: "change is ready but waiting for release",
		},
		{
			name:       "undelivered",
			check:      map[string]any{"verdict": "undelivered", "reason": "not rolled out yet"},
			wantDetail: "not rolled out yet",
		},
		{
			name:       "needs_user",
			check:      map[string]any{"verdict": "needs_user", "reason": "confirm rollout window"},
			wantDetail: "confirm rollout window",
		},
	}

	for _, tc := range cases {
		for _, advanceLedger := range []bool{false, true} {
			mode := "same_turn_joins"
			if advanceLedger {
				mode = "ledger_advanced_preserves_source_and_report"
			}
			for _, order := range []string{"QBS", "SBQ"} {
				t.Run(tc.name+"/"+mode+"/"+order, func(t *testing.T) {
					scopeTest(t, func(t *testing.T, w *scopeWorld) {
						var ledger struct {
							Since time.Time                 `json:"since"`
							Turns map[string]map[string]any `json:"turns"`
						}
						if err := json.Unmarshal(w.st.rawSetting(stopTurns), &ledger); err != nil {
							t.Fatal(err)
						}
						turn := ledger.Turns[stopTask]
						delete(turn, "signal")
						judged := turn["judged"].(map[string]any)
						judged["owed"] = true
						judged["check"] = tc.check
						w.st.seedSetting(stopTurns, ledger)

						question := w.kept(stopAgent, "question", w.work.Add(time.Second))
						blocked := w.kept(scopeOther, "blocked", w.born.Add(-time.Millisecond))
						stopKey := w.work.Format(time.RFC3339Nano)
						qCopy, bCopy := question.copy(), blocked.copy()
						qCopy["NotBefore"] = w.born.Add(time.Hour)
						w.raise(qCopy, bCopy)
						w.busy(true)
						w.life(func(svc *assistant.Service) { w.passes(svc) })

						if sends := w.hub.snapshotSends(); len(sends) != 0 {
							t.Fatalf("sent while supervisor was busy: %+v", sends)
						}
						sig := w.noted()
						if sig.Key != stopKey || sig.Told == nil || sig.TakenBack {
							t.Fatalf("judged stop not acknowledged at queue admission: %+v", sig)
						}

						var relay struct {
							Queue map[string][]struct{ Signals string }
						}
						if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil || len(relay.Queue[rewoundChat]) != 1 {
							t.Fatalf("expected one queued batch while supervisor is busy: %+v (%v)", relay, err)
						}
						var queuedSignals []struct {
							Kind, Key, Machine, Session string
							Unfinished                  bool
						}
						if err := json.Unmarshal([]byte(relay.Queue[rewoundChat][0].Signals), &queuedSignals); err != nil {
							t.Fatal(err)
						}
						var idleFound bool
						for _, g := range queuedSignals {
							if g.Kind == "idle" && g.Key == stopKey {
								idleFound = true
								if g.Unfinished {
									t.Errorf("expected non-unfinished judged stop, got Unfinished=true: %+v", g)
								}
								if g.Machine != turn["machine"] || g.Session != stopAgent {
									t.Errorf("judged stop lost source at queueing: %+v", g)
								}
							}
						}
						if !idleFound {
							t.Fatalf("judged stop missing from queued batch: %+v", queuedSignals)
						}

						orderQueuedStopBatch(t, w, order, *sig.Told, map[byte]string{
							'S': stopKey, 'Q': question.at.Format(time.RFC3339Nano), 'B': blocked.at.Format(time.RFC3339Nano),
						})

						if advanceLedger {
							var rawLedger map[string]json.RawMessage
							if err := json.Unmarshal(w.st.rawSetting(stopTurns), &rawLedger); err != nil {
								t.Fatal(err)
							}
							var turns map[string]map[string]any
							if err := json.Unmarshal(rawLedger["turns"], &turns); err != nil {
								t.Fatal(err)
							}
							turn = turns[stopTask]
							delete(turn, "signal")
							judged = turn["judged"].(map[string]any)
							judged["owed"], judged["work"] = false, w.born
							turn["work"], turn["session"] = w.born, scopeOther
							rawLedger["turns"], _ = json.Marshal(turns)
							w.st.seedSetting(stopTurns, rawLedger)
						}

						w.busy(false)
						w.life(func(svc *assistant.Service) { w.passes(svc) })

						sends := w.hub.snapshotSends()
						if len(sends) != 1 || sends[0].SessionID != rewoundChat {
							t.Fatalf("want one delivered message to supervisor, got %+v", sends)
						}
						text := sends[0].Text
						if !advanceLedger {
							joined, joinedCount := stopBatchEntry(text, "signal=idle+report")
							report, reportCount := stopBatchEntry(text, "signal=report")
							if joinedCount != 1 || !strings.Contains(joined, "session_id="+stopAgent) ||
								!strings.Contains(joined, tc.wantDetail) || !strings.Contains(joined, question.words) ||
								strings.Contains(joined, blocked.words) {
								t.Errorf("want judged stop joined with its same-source report under %s, got:\n%s", stopAgent, text)
							}
							if reportCount != 1 || !strings.Contains(report, "session_id="+scopeOther) ||
								!strings.Contains(report, blocked.words) || strings.Contains(report, question.words) ||
								strings.Contains(report, tc.wantDetail) {
								t.Errorf("want other Agent's blocked report kept separate, got:\n%s", text)
							}
							if idle, n := stopBatchEntry(text, "signal=idle"); n != 0 {
								t.Errorf("unexpected unjoined idle entry: %s", idle)
							}
						} else {
							idle, idleCount := stopBatchEntry(text, "signal=idle")
							wantLast := "The crash is fixed, " + stopReason
							if idleCount != 1 || !strings.Contains(idle, tc.wantDetail) ||
								!strings.Contains(idle, wantLast) || strings.Contains(idle, blocked.words) ||
								strings.Contains(idle, "session_id="+scopeOther) ||
								!strings.Contains(idle, "session_id="+stopAgent) {
								t.Errorf("want judged stop to retain %s source after ledger advance, got:\n%s", stopAgent, text)
							}
							entries := allStopBatchEntries(text, "signal=report")
							if len(entries) != 2 {
								t.Fatalf("want both admitted reports preserved (question + blocked), got %d entries:\n%s", len(entries), text)
							}
							var sawQuestion, sawBlocked bool
							for _, entry := range entries {
								if strings.Contains(entry, question.words) {
									sawQuestion = true
									if !strings.Contains(entry, "session_id="+stopAgent) || strings.Contains(entry, blocked.words) {
										t.Errorf("question report misattributed or mixed:\n%s", entry)
									}
								}
								if strings.Contains(entry, blocked.words) {
									sawBlocked = true
									if !strings.Contains(entry, "session_id="+scopeOther) || strings.Contains(entry, question.words) {
										t.Errorf("blocked report misattributed or mixed:\n%s", entry)
									}
								}
							}
							if !sawQuestion || !sawBlocked {
								t.Errorf("missing expected reports (question=%t blocked=%t) in:\n%s", sawQuestion, sawBlocked, text)
							}
						}
						if n := queueLenFor(w.st, rewoundChat); n != 0 {
							t.Errorf("queue after delivery has %d messages", n)
						}
					})
				})
			}
		}
	}
}

func allStopBatchEntries(text, signal string) []string {
	var out []string
	var cur strings.Builder
	active := false
	flush := func() {
		if active {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if _, marker, ok := strings.Cut(line, "signal="); ok {
			flush()
			if end := strings.IndexFunc(marker, func(r rune) bool { return r != '+' && r != '_' && (r < 'a' || r > 'z') }); end >= 0 {
				marker = marker[:end]
			}
			active = "signal="+marker == signal
		}
		if active {
			cur.WriteString(line + "\n")
		}
	}
	flush()
	return out
}

func checkStopBatchReceipts(t *testing.T, w *scopeWorld, onceID, stopKey string, reports ...scopeReport) {
	t.Helper()
	type signal struct{ Kind, Report, Session, Key string }
	var receipts map[string]struct {
		Message string
		At      time.Time
		Signal  signal
	}
	if err := json.Unmarshal(w.st.rawSetting("assistant.rewind_told"), &receipts); err != nil {
		t.Fatal(err)
	}
	want := map[string]signal{stopKey: {Kind: "idle", Key: stopKey}}
	for _, report := range reports {
		key := report.at.Format(time.RFC3339Nano)
		want[key] = signal{Kind: "report", Report: report.kind, Session: report.agent, Key: key}
	}
	for _, got := range receipts {
		if s, ok := want[got.Signal.Key]; !ok || got.Signal != s || got.Message != onceID || got.At.IsZero() {
			t.Errorf("unexpected delivery receipt: %+v", got)
		}
		delete(want, got.Signal.Key)
	}
	if len(want) != 0 {
		t.Errorf("missing delivery receipts: %+v", want)
	}
}

func orderQueuedStopBatch(t *testing.T, w *scopeWorld, order string, admitted time.Time, keys map[byte]string) {
	t.Helper()
	var relay map[string]json.RawMessage
	if err := json.Unmarshal(w.st.rawSetting(relaySettingKey), &relay); err != nil {
		t.Fatal(err)
	}
	var queue map[string][]map[string]any
	if err := json.Unmarshal(relay["queue"], &queue); err != nil || len(queue[rewoundChat]) != 1 {
		t.Fatalf("want one queued batch: %s (%v)", relay["queue"], err)
	}
	var pending map[string]json.RawMessage
	if raw := relay["supervise_pending"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &pending); err != nil || len(pending) != 0 {
			t.Fatalf("signals not acknowledged at queue admission: %s (%v)", raw, err)
		}
	}
	msg := queue[rewoundChat][0]
	raw, _ := msg["signals"].(string)
	var signals []map[string]any
	if err := json.Unmarshal([]byte(raw), &signals); err != nil || len(signals) != len(order) {
		t.Fatalf("want all three separate signals in the receipt: %s (%v)", raw, err)
	}
	byKey := make(map[string]map[string]any, len(signals))
	for _, g := range signals {
		key, _ := g["Key"].(string)
		byKey[key] = g
	}
	var scoped []supervisequeue.TurnScoped
	for i := range len(order) {
		kind := order[i]
		g := byKey[keys[kind]]
		if g == nil || kind == 'Q' && (g["Kind"] != "report" || g["Report"] != "question" || g["Session"] != stopAgent) ||
			kind == 'B' && (g["Kind"] != "report" || g["Report"] != "blocked" || g["Session"] != scopeOther) || kind == 'S' && g["Kind"] != "idle" {
			t.Fatalf("wrong queued signal for %c: %+v", kind, g)
		}
		signals[i] = g
		at, err := time.Parse(time.RFC3339Nano, g["At"].(string))
		if err != nil {
			t.Fatal(err)
		}
		machine, session := g["Machine"].(string), g["Session"].(string)
		if kind == 'S' {
			machine, session = byKey[keys['Q']]["Machine"].(string), stopAgent
		}
		when := supervisequeue.SignalTurnTime(kind != 'S', kind == 'S', keys[kind], time.Time{}, at)
		scoped = append(scoped, supervisequeue.NewTurnScoped(stopTask, keys[kind], kind != 'S', kind == 'S', when, at).
			Of(supervisequeue.NewTurnAgent(machine, session)))
	}
	msg["signals"] = mustMarshalSignals(t, signals)
	var err error
	if relay["queue"], err = json.Marshal(queue); err != nil {
		t.Fatal(err)
	}
	w.st.seedSetting(relaySettingKey, relay)
	var ledger map[string]json.RawMessage
	if err := json.Unmarshal(w.st.rawSetting(stopTurns), &ledger); err != nil {
		t.Fatal(err)
	}
	var marks map[string]supervisequeue.TurnHandledMark
	supervisequeue.RecordTurnHandled(&marks, scoped, func(g supervisequeue.TurnScoped) supervisequeue.TurnScoped { return g }, admitted)
	if ledger["turn_handled"], err = json.Marshal(marks); err != nil {
		t.Fatal(err)
	}
	w.st.seedSetting(stopTurns, ledger)
}

// stopBatchEntry returns one whole rendered signal entry, including its report text on following lines.
func stopBatchEntry(text, signal string) (string, int) {
	var entry strings.Builder
	count, active := 0, false
	for _, line := range strings.Split(text, "\n") {
		if _, marker, ok := strings.Cut(line, "signal="); ok {
			if end := strings.IndexFunc(marker, func(r rune) bool { return r != '+' && r != '_' && (r < 'a' || r > 'z') }); end >= 0 {
				marker = marker[:end]
			}
			active = "signal="+marker == signal
			if active {
				count++
			}
		}
		if active {
			entry.WriteString(line + "\n")
		}
	}
	return entry.String(), count
}
