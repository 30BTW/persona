// Space recordings entry (#13529) on a domain space home: GET /recordings merges track-saved recordings with a
// `space` field on each row; there is no server space filter, so this panel filters client-side and opens the existing
// recording detail route (/kb/recordings/<id>, hosted by the recording module's detail slot).
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../../i18n";
import { credentialOwner, isAbort, subscribeCredentialOwner } from "../../../lib/api";
import { navigate } from "../../../lib/router";
import { listRecordings, recordingsForSpace, recordingName, type SpaceRecordingRow } from "../../../lib/space-entries";
import { Button } from "../../../ui/atoms";
import { IconTile, Tag } from "../../assistant/parts";
import { Empty } from "../../assistant/empty";
import { recordingKindLabel, recordingStateLabel } from "./labels";
import { PanelError, PanelLoading } from "./EntryBits";

interface RecordingsState {
  scope: string;
  rows: SpaceRecordingRow[] | null;
  loadError: boolean;
}

const emptyRecordingsState = (scope: string): RecordingsState => ({
  scope,
  rows: null,
  loadError: false,
});

export function SpaceRecordingsEntryPanel({ slug, spaceTitle }: { slug: string; spaceTitle: string; readOnly?: boolean; onMutated?: () => void }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([owner, slug]);
  const [state, setState] = useState<RecordingsState>(() => emptyRecordingsState(scopeKey));
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const loadSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const epoch = scopeEpochRef.current;
    if (!mountedRef.current || credentialOwner() !== owner) return;
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    const seq = ++loadSeqRef.current;
    setState((prev) =>
      prev.scope === scopeKey && !prev.loadError
        ? prev
        : { scope: scopeKey, rows: prev.scope === scopeKey ? prev.rows : null, loadError: false },
    );
    const isCurrent = () =>
      mountedRef.current &&
      epoch === scopeEpochRef.current &&
      seq === loadSeqRef.current &&
      !ac.signal.aborted &&
      credentialOwner() === owner;
    try {
      const all = await listRecordings(ac.signal);
      if (!isCurrent()) return;
      setState({ scope: scopeKey, rows: recordingsForSpace(all, slug), loadError: false });
    } catch (err) {
      if (!isCurrent() || isAbort(err)) return;
      setState({ scope: scopeKey, rows: null, loadError: true });
    }
  }, [owner, scopeKey, slug]);

  useEffect(() => {
    scopeEpochRef.current += 1;
    setState((prev) => (prev.scope === scopeKey && prev.rows === null && !prev.loadError ? prev : emptyRecordingsState(scopeKey)));
    void load();
    return () => {
      scopeEpochRef.current += 1;
      loadSeqRef.current += 1;
      abortRef.current?.abort();
      abortRef.current = null;
    };
  }, [load, scopeKey]);

  const inScope = state.scope === scopeKey;
  const rows = inScope ? state.rows : null;
  const loadError = inScope ? state.loadError : false;

  const open = (id: string) => navigate({ name: "kb", kind: "recordings", id });

  return (
    <div data-testid="space-entry-panel-recordings" className="flex flex-col gap-4">
      <p className="text-meta leading-relaxed text-ink-2">{t("space-entries.recordings_intro", { space: spaceTitle || slug })}</p>

      {rows === null && !loadError && <PanelLoading />}
      {loadError && <PanelError onRetry={() => void load()} message={t("space-entries.recordings_load_failed")} testId="space-entry-error-recordings" />}
      {rows && rows.length === 0 && (
        <Empty icon="mic" title={t("space-entries.recordings_empty")} />
      )}
      {rows && rows.length > 0 && (
        <ul data-testid="space-recording-list" className="flex flex-col gap-2">
          {rows.map((r) => {
            const state = recordingStateLabel(r.recap_state ?? undefined);
            const title = recordingName(r) || t("space-entries.recording_untitled");
            return (
              <li key={r.id} data-testid="space-recording-row" className="flex items-start gap-3 rounded-card bg-surface p-3 shadow-card">
                <IconTile icon="mic" tone="accent" />
                <div className="min-w-0 flex-1">
                  <p className="truncate text-meta font-medium text-ink">{title}</p>
                  <p className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-3">
                    <Tag tone="neutral">{recordingKindLabel(r.kind)}</Tag>
                    {r.started_at && (
                      <span>{formatDate(r.started_at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}</span>
                    )}
                    {state && (
                      <Tag tone={r.recap_state === "failed" ? "red" : r.recap_state === "ready" ? "green" : "attention"}>
                        {state}
                      </Tag>
                    )}
                  </p>
                </div>
                <Button
                  tone="quiet"
                  size="sm"
                  icon="play"
                  testId="space-recording-open"
                  aria-label={t("space-entries.recording_open_hint")}
                  onClick={() => open(r.id)}
                >
                  {t("space-entries.recording_open")}
                </Button>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
