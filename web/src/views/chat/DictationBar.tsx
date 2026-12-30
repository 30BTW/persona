import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { editorText, joinInline, replaceInlineRange, sliceInline, type InlineDocument, type InlineSelection } from "../../lib/inline-mentions";
import { Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import type { DictationDraftBridge } from "./ComposerDictation";
import { DictationEngine, type DictationPhase } from "./dictation-engine";
import { DictationWave } from "./DictationWave";

const WORD_END = /[a-z0-9]$/i;
const WORD_START = /^[a-z0-9]/i;
const BOUNDARY_WORD_END = /[\p{L}\p{N}]$/u;
const BOUNDARY_WORD_START = /^[\p{L}\p{N}]/u;

function isCleanBoundary(left: string, right: string): boolean {
  if (!left || !right) return true;
  return !(BOUNDARY_WORD_END.test(left) && BOUNDARY_WORD_START.test(right));
}

type UniqueMatchResult =
  | { status: "none" }
  | { status: "ambiguous" }
  | { status: "unique"; index: number };

function findUniqueCleanMatch(
  text: string,
  needle: string,
  requireLeftBoundary: boolean,
  requireRightBoundary: boolean,
): UniqueMatchResult {
  if (!needle || needle.length > text.length) return { status: "none" };
  let matchedIdx = -1;
  let from = 0;
  while (from <= text.length - needle.length) {
    const idx = text.indexOf(needle, from);
    if (idx < 0) break;
    const leftOk = !requireLeftBoundary || isCleanBoundary(text.slice(0, idx), needle);
    const rightOk = !requireRightBoundary || isCleanBoundary(needle, text.slice(idx + needle.length));
    if (leftOk && rightOk) {
      if (matchedIdx >= 0) return { status: "ambiguous" };
      matchedIdx = idx;
    }
    from = idx + 1;
  }
  return matchedIdx >= 0 ? { status: "unique", index: matchedIdx } : { status: "none" };
}

function relocateDictationRange(
  lastDocText: string,
  start: number,
  end: number,
  currentText: string,
): InlineSelection | null {
  if (currentText === lastDocText) return [start, end];
  if (!lastDocText || !currentText) return null;

  const before = lastDocText.slice(0, start);
  const span = lastDocText.slice(start, end);
  const after = lastDocText.slice(end);
  const suffixFromStart = span + after;
  const prefixToEnd = before + span;
  const needCleanStart = before.length === 0;
  const needCleanEnd = after.length === 0;

  // Evaluate relaxed whole-document uniqueness first so a strict match cannot
  // bypass a glued duplicate copy (e.g. "xA hello\nA hello" or "hello A\nhello Ax").
  const wholeMatch = findUniqueCleanMatch(
    currentText,
    lastDocText,
    needCleanStart,
    needCleanEnd,
  );
  if (wholeMatch.status === "ambiguous") return null;

  const dualAnchored =
    currentText.startsWith(lastDocText) && currentText.endsWith(lastDocText);
  if (wholeMatch.status === "unique") {
    if (!dualAnchored) {
      return [start + wholeMatch.index, end + wholeMatch.index];
    }
    // Under dual anchors, accept only when the unique match has clean word
    // boundaries on both sides (preserves "apple\na", "a\napple",
    // "A hellox\nA hello", and "hello A\nxhello A", while rejecting
    // "A helloA hello" and "hello Ahello A").
    const leftClean =
      needCleanStart || isCleanBoundary(currentText.slice(0, wholeMatch.index), lastDocText);
    const rightClean =
      needCleanEnd ||
      isCleanBoundary(lastDocText, currentText.slice(wholeMatch.index + lastDocText.length));
    if (leftClean && rightClean) {
      return [start + wholeMatch.index, end + wholeMatch.index];
    }
    return null;
  }

  if (dualAnchored) return null;

  const suffixAnchored = suffixFromStart.length > 0 && currentText.endsWith(suffixFromStart);
  const prefixAnchored = prefixToEnd.length > 0 && currentText.startsWith(prefixToEnd);
  if (suffixAnchored && prefixAnchored) return null;

  if (suffixAnchored) {
    const suffixNewStart = currentText.length - suffixFromStart.length;
    const suffixUnique = findUniqueCleanMatch(currentText, suffixFromStart, true, after.length === 0);
    if (suffixUnique.status === "unique" && suffixUnique.index === suffixNewStart) {
      return [suffixNewStart, suffixNewStart + span.length];
    }
    return null;
  }

  if (prefixAnchored) {
    const prefixUnique = findUniqueCleanMatch(currentText, prefixToEnd, before.length === 0, true);
    if (prefixUnique.status === "unique" && prefixUnique.index === 0) {
      return [start, end];
    }
    return null;
  }

  return null;
}

export function DictationBar({ draft, doc, selection, onDone, onPhase }: { draft: DictationDraftBridge; doc?: InlineDocument; selection: InlineSelection | null; onDone: () => void; onPhase: (active: boolean) => void }) {
  const [phase, setPhase] = useState<DictationPhase>("starting");
  const [backend, setBackend] = useState<"hub" | "native" | "browser">();
  const backendRef = useRef<"hub" | "native" | "browser" | undefined>(undefined);
  const [seconds, setSeconds] = useState(0), [spinner, setSpinner] = useState(false);
  const level = useRef(0);
  const draftRef = useRef(draft); draftRef.current = draft;
  const callbacks = useRef({ onDone, onPhase }); callbacks.current = { onDone, onPhase };
  const engine = useRef<DictationEngine | null>(null);
  useEffect(() => {
    let mounted = true;
    const baseDoc = selection && doc ? doc : draftRef.current.docNow.current;
    const baseText = editorText(baseDoc);
    const range: InlineSelection = selection && selection[0] >= 0 && selection[0] <= selection[1] && selection[1] <= baseText.length
      ? selection
      : [baseText.length, baseText.length];
    const initialReplaced = sliceInline(baseDoc, range[0], range[1]);
    let state = {
      lastDocText: baseText,
      start: range[0],
      end: range[1],
      written: false,
      replaced: initialReplaced,
      replacedText: editorText(initialReplaced),
      caret: range[0],
    };
    const scheduleSelection = () => {
      requestAnimationFrame(() => {
        const current = draftRef.current;
        if (!mounted || current.keyNow.current !== current.key) return;
        const field = current.input.current;
        field?.setSelectionRange(state.caret, state.caret);
        if (field?.element) field.element.scrollTop = field.element.scrollHeight;
      });
    };
    callbacks.current.onPhase(true);
    const e = new DictationEngine({ phase: setPhase, backend: value => { backendRef.current = value; setBackend(value); },
      text: text => {
        const d = draftRef.current;
        if (!mounted || d.keyNow.current !== d.key || !d.canWrite()) return;
        const currentDoc = d.docNow.current;
        const currentText = editorText(currentDoc);
        const relocated = relocateDictationRange(state.lastDocText, state.start, state.end, currentText);
        if (!text) {
          if (!state.written) return;
          if (!relocated) {
            state = {
              lastDocText: currentText,
              start: currentText.length,
              end: currentText.length,
              written: false,
              replaced: [],
              replacedText: "",
              caret: currentText.length,
            };
            return;
          }
          const [rStart, rEnd] = relocated;
          const next = replaceInlineRange(currentDoc, rStart, rEnd, state.replaced);
          state = {
            ...state,
            lastDocText: editorText(next),
            start: rStart,
            end: rStart + state.replacedText.length,
            written: false,
            caret: rStart,
          };
          d.apply(next);
          scheduleSelection();
          return;
        }
        let targetStart: number;
        let targetEnd: number;
        let replaced = state.replaced;
        let replacedText = state.replacedText;
        if (relocated) {
          [targetStart, targetEnd] = relocated;
        } else {
          targetStart = currentText.length;
          targetEnd = currentText.length;
          replaced = [];
          replacedText = "";
        }
        const before = sliceInline(currentDoc, 0, targetStart), after = sliceInline(currentDoc, targetEnd);
        const left = editorText(before), right = editorText(after);
        const prefix = WORD_END.test(left) && WORD_START.test(text) ? " " : "";
        const suffix = WORD_END.test(text) && WORD_START.test(right) ? " " : "";
        const piece = prefix + text + suffix;
        const next = joinInline(before, [piece], after);
        const caret = targetStart + prefix.length + text.length;
        state = {
          lastDocText: editorText(next),
          start: targetStart,
          end: targetStart + piece.length,
          written: true,
          replaced,
          replacedText,
          caret,
        };
        d.apply(next);
        scheduleSelection();
      },
      level: n => { level.current = n; },
      done: cancelled => {
        const wasMounted = mounted;
        mounted = false;
        const d = draftRef.current;
        const sameKey = d.keyNow.current === d.key;
        const currentDoc = d.docNow.current;
        const currentText = editorText(currentDoc);
        const relocated = relocateDictationRange(state.lastDocText, state.start, state.end, currentText);
        let finalStart = state.caret;
        let finalEnd = state.caret;
        if (cancelled) {
          if (wasMounted && sameKey && d.canWrite()) {
            if (state.written && relocated) {
              const [rStart, rEnd] = relocated;
              const next = replaceInlineRange(currentDoc, rStart, rEnd, state.replaced);
              d.apply(next);
              finalStart = rStart;
              finalEnd = rStart + state.replacedText.length;
            } else if (!state.written && relocated) {
              finalStart = relocated[0];
              finalEnd = relocated[1];
            } else {
              finalStart = currentText.length;
              finalEnd = currentText.length;
            }
          }
        } else if (relocated) {
          const delta = relocated[0] - state.start;
          finalStart = Math.max(0, Math.min(currentText.length, state.caret + delta));
          finalEnd = finalStart;
        } else {
          finalStart = currentText.length;
          finalEnd = currentText.length;
        }
        callbacks.current.onPhase(false);
        callbacks.current.onDone();
        if (!wasMounted || !sameKey) return;
        setTimeout(() => {
          const current = draftRef.current;
          if (current.keyNow.current !== current.key) return;
          const field = current.input.current;
          field?.focus({ preventScroll: true });
          field?.setSelectionRange(finalStart, finalEnd);
        }, 0);
      },
      error: code => { const key = code === "not-allowed" || code === "service-not-allowed" ? "permission" : code === "speech-denied" ? "speech_permission" : code === "audio-capture" ? "no_mic" : ["upstream_busy", "no_upstream", "unavailable", "upstream_unavailable", "upstream_failed", "upstream_forbidden"].includes(code) || (code === "network" && backendRef.current === "hub") ? "service_unavailable" : code === "network" ? "network" : "retry"; toast(t(`chat-dictation.${key}`), "error"); } });
    engine.current = e; e.start();
    const escape = (event: KeyboardEvent) => { if (event.key === "Escape") { event.preventDefault(); event.stopImmediatePropagation(); e.cancel(); } };
    window.addEventListener("keydown", escape, true);
    return () => { mounted = false; window.removeEventListener("keydown", escape, true); e.dispose(); callbacks.current.onPhase(false); };
  }, []);
  useEffect(() => {
    if (phase !== "listening" || backend !== "browser") return;
    let disposed = false, stream: MediaStream | undefined, context: AudioContext | undefined, frame = 0;
    const decay = setInterval(() => { level.current *= 0.8; }, 100);
    void (async () => {
      try {
        stream = await navigator.mediaDevices.getUserMedia({ audio: true });
        if (disposed) { stream.getTracks().forEach(track => track.stop()); return; }
        context = new AudioContext();
        const analyser = context.createAnalyser(); analyser.fftSize = 1024;
        context.createMediaStreamSource(stream).connect(analyser);
        const samples = new Float32Array(analyser.fftSize);
        const update = () => {
          analyser.getFloatTimeDomainData(samples);
          let sum = 0; for (const sample of samples) sum += sample * sample;
          const db = 20 * Math.log10(Math.max(Math.sqrt(sum / samples.length), 0.000001));
          level.current = Math.max(0, Math.min(1, (db + 50) / 36));
          frame = requestAnimationFrame(update);
        };
        update();
      } catch { /* The speech activity envelope remains available. */ }
    })();
    return () => { disposed = true; clearInterval(decay); cancelAnimationFrame(frame); stream?.getTracks().forEach(track => track.stop()); void context?.close(); };
  }, [phase, backend]);
  useEffect(() => { if (phase !== "listening") return; const id = setInterval(() => setSeconds(n => n + 1), 1000); return () => clearInterval(id); }, [phase]);
  useEffect(() => { if (phase !== "finishing") { setSpinner(false); return; } const id = setTimeout(() => setSpinner(true), 150); return () => clearTimeout(id); }, [phase]);
  return <div data-dictation-control data-dictation-strip className="flex h-composer-tool min-w-0 flex-1 items-center gap-2" style={{ animation: "fade-in 150ms ease-out" }}>
    <button type="button" className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-full bg-hover text-ink-2 transition-[background-color,color,opacity,transform] duration-150 hover:bg-hover-2 active:scale-[0.94]" title={t("chat-dictation.cancel")} aria-label={t("chat-dictation.cancel")} onMouseDown={e => e.preventDefault()} onClick={() => engine.current?.cancel()}><Icon name="x" size={14} stroke={2.2} /></button>
    <span className={`size-1.5 shrink-0 rounded-full ${phase === "listening" ? "bg-danger-fill dictation-recording-dot" : "bg-ink-3"}`} />
    <span className="shrink-0 whitespace-nowrap text-xs text-ink-2 tabular-nums">{phase === "starting" ? t("chat-dictation.starting") : phase === "finishing" ? t("chat-dictation.finishing") : `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`}</span>
    {phase === "listening" && <span role="status" className="sr-only">{t("chat-dictation.listening")}</span>}
    <DictationWave level={level} paused={phase === "finishing"} />
    <button type="button" className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-full bg-ink text-surface transition-[background-color,color,opacity,transform] duration-150 enabled:hover:opacity-90 active:scale-[0.94]" aria-label={t("chat-dictation.stop")} title={t("chat-dictation.stop")} onMouseDown={e => e.preventDefault()} onClick={() => engine.current?.stop()}>{spinner ? <Spinner /> : <Icon name="stop" size={12} />}</button>
  </div>;
}
