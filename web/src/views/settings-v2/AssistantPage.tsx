// Settings v2 Assistant page (#23508):
// Cleanly focuses on assistant identity, About me profile, Avatar picker,
// multi-assistant management, and runtime location / working directory —
// decoupling them from the legacy AssistantSettings monolith.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { mainRuntimeDetails, type MainExecution } from "../../lib/main-runtime";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { refreshAssistant, useStore } from "../../lib/store";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { PersonaAvatar, usePersona } from "../assistant/Persona";
import { PersonaPicker } from "../assistant/PersonaPicker";
import { textareaClass } from "../assistant/parts";
import { aboutMeSaves } from "../settings/about-me-saves";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { ManagersSettings } from "../settings/ManagersSettings";
import { Group, Pill, Row } from "../settings/SettingsParts";

interface AssistantOverviewState {
  manager?: string;
  machine_id?: string;
  main?: string;
  main_machine_id?: string;
  cwd?: string;
  timezone?: string;
  notes?: string;
  notes_effective?: string;
}

export interface AssistantPageProps {
  manager?: string;
  onIntegrations: () => void;
}

export function AssistantPage({ manager, onIntegrations }: AssistantPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <AssistantPageInner
          key={JSON.stringify([target, owner])}
          manager={target}
          owner={owner}
          onIntegrations={onIntegrations}
        />
      )}
    </ConfigurationManager>
  );
}

function AssistantPageInner({
  manager,
  owner,
  onIntegrations,
}: {
  manager: string;
  owner: string;
  onIntegrations: () => void;
}) {
  const [info, setInfo] = useState<AssistantOverviewState | null>(null);
  const [execution, setExecution] = useState<MainExecution | null>(null);
  const [error, setError] = useState("");
  const [notesSaves] = useState(() => aboutMeSaves(manager, owner));
  const persona = usePersona();
  const machines = useStore((s) => s.machines);
  const readAbort = useRef<AbortController | null>(null);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager },
      }),
    [manager],
  );

  const load = useCallback(() => {
    readAbort.current?.abort();
    const ac = new AbortController();
    readAbort.current = ac;
    setError("");
    scopedApi<AssistantOverviewState>("/assistant", { signal: ac.signal }).then(
      (r) => {
        if (!ac.signal.aborted) setInfo(r);
      },
      (e) => {
        if (!ac.signal.aborted && !isAbort(e)) setError(errorText(e));
      },
    );
    scopedApi<MainExecution>("/assistant?view=main-runtime", { signal: ac.signal }).then(
      (r) => {
        if (!ac.signal.aborted) setExecution(r);
      },
      () => {
        if (!ac.signal.aborted) setExecution(null);
      },
    );
  }, [scopedApi]);

  useEffect(() => {
    load();
    return () => readAbort.current?.abort();
  }, [load]);

  const machine = machines.find((m) => m.id === info?.machine_id);
  const machineName = machine?.name || info?.machine_id || "";
  // A report routed through another node than the main chat's is not this main chat's.
  const routed = Boolean(info?.main_machine_id && execution?.machine_id && execution.machine_id !== info.main_machine_id);
  const runtime = routed ? {} : mainRuntimeDetails(info?.main, execution ?? undefined);
  const originalNotes = info?.notes ?? info?.notes_effective ?? "";
  const usingHubNotes = Boolean(info && info.notes === undefined && originalNotes);

  if (!info && !error) return <Loading />;

  return (
    <>
      <div className="sv2-assistant-hero" data-settings-assistant-hero="">
        <PersonaAvatar
          size={44}
          fallback={
            <span className="flex size-11 shrink-0 items-center justify-center rounded-full bg-ink text-surface">
              <Icon name="spark" size={18} />
            </span>
          }
        />
        <div className="min-w-0 flex-1">
          <div className="truncate text-body font-semibold text-ink">{persona.name}</div>
          <div className="truncate text-label text-ink-3">
            {machineName
              ? t("settings-assistantsettings.subtitle_on", { machine: machineName })
              : t("settings-assistantsettings.subtitle")}
          </div>
        </div>
        {machine && (
          <Pill tone={machine.online ? "green" : undefined}>
            {machine.online ? t("settings-assistantsettings.online") : t("settings-assistantsettings.offline")}
          </Pill>
        )}
      </div>

      {error && (
        <div className="mb-4 flex items-center gap-3">
          <p role="alert" className="min-w-0 flex-1 break-words text-meta text-red">
            {error}
          </p>
          <Button icon="retry" onClick={load}>
            {t("settings-assistantsettings.retry")}
          </Button>
        </div>
      )}

      <Group
        anchor="knows"
        title={t("settings-assistantsettings.about_me")}
        right={usingHubNotes ? <span className="text-submeta text-ink-3">{t("settings-assistantsettings.from_hub")}</span> : undefined}
      >
        {info && (
          <AboutMeEditor
            notesSaves={notesSaves}
            info={info}
            onSaved={(notes) => setInfo((cur) => (cur ? { ...cur, notes, notes_effective: notes.trim() } : cur))}
          />
        )}
      </Group>

      <Group anchor="avatar" title={t("settings.avatar")}>
        <PersonaPicker onExtensions={onIntegrations} />
      </Group>

      <ManagersSettings title={t("settings-v2.section_assistants")} anchor="managers" showFooter={false} />

      <Group anchor="runs-on" title={t("settings-assistantsettings.runs_on_title")}>
        <Row
          anchor="runs-on-machine"
          label={t("settings-assistantsettings.machine")}
          hint={!machineName ? t("settings-assistantsettings.runs_on_none") : undefined}
          wrapHint
        >
          <span className="max-w-56 truncate">{machineName || t("settings-assistantsettings.machine_none")}</span>
        </Row>
        {runtime.place && (
          <Row label={t("settings-assistantsettings.main_place")}>
            <span data-main-runtime-place className="max-w-56 truncate" title={runtime.place}>
              {runtime.place}
            </span>
          </Row>
        )}
        {runtime.runtime && (
          <Row label={t("settings-assistantsettings.main_runtime")} hint={runtime.note} wrapHint>
            <span data-main-runtime-tool className="max-w-56 truncate" title={runtime.runtime}>
              {runtime.runtime}
            </span>
          </Row>
        )}
        <Row anchor="runs-on-cwd" label={t("settings-assistantsettings.cwd")} mono stackOnNarrow>
          <span className="max-w-72 truncate" title={info?.cwd}>
            {info?.cwd || "~/.persona/assistant"}
          </span>
        </Row>
        {info?.timezone && <Row label={t("settings-assistantsettings.timezone")}>{info.timezone}</Row>}
      </Group>
    </>
  );
}

/** "About me": persisted via aboutMeSaves on Save or when leaving with edits. */
function AboutMeEditor({
  notesSaves,
  info,
  onSaved,
}: {
  notesSaves: ReturnType<typeof aboutMeSaves>;
  info: AssistantOverviewState;
  onSaved: (notes: string) => void;
}) {
  const original = info.notes ?? info.notes_effective ?? "";
  const [text, setText] = useState(() => notesSaves.pending?.value ?? notesSaves.saved ?? original);
  const [base, setBase] = useState(() => notesSaves.saved ?? original);
  const [busy, setBusy] = useState(false);
  const changed = text !== base;
  const latest = useRef({ text, changed });
  latest.current = { text, changed };
  const editor = useRef({ generation: 0, mounted: false });
  const onSavedRef = useRef(onSaved);
  onSavedRef.current = onSaved;

  const acknowledge = useCallback(
    async (value: string, promise: Promise<boolean>, quiet: boolean, notify = true) => {
      const generation = editor.current.generation;
      if (editor.current.mounted) setBusy(true);
      const current = () => notesSaves.current(generation) && (quiet || editor.current.mounted);
      try {
        if (!(await promise) || !current()) return;
        if (editor.current.mounted) {
          setBase(value);
          onSavedRef.current(value);
          void refreshAssistant().catch(() => {});
        }
        if (notify) {
          toast(t(quiet ? "settings-assistantsettings.about_saved" : "settings-assistantsettings.saved_new_chats"), "ok");
        }
      } catch (e) {
        if (current() && (notify || latest.current.text === value)) {
          toast(t("settings-assistantsettings.about_save_failed", { error: errorText(e) }), "error");
        }
      } finally {
        if (current() && editor.current.mounted) setBusy(false);
      }
    },
    [notesSaves],
  );

  const save = useCallback(
    (value = text, quiet = false) => acknowledge(value, notesSaves.save(value), quiet),
    [acknowledge, notesSaves, text],
  );

  useEffect(() => {
    editor.current = { generation: notesSaves.attach(), mounted: true };
    const pending = notesSaves.pending;
    if (pending) {
      void acknowledge(pending.value, pending.promise, true, false);
    } else if (notesSaves.saved !== undefined) {
      setBase(notesSaves.saved);
      onSavedRef.current(notesSaves.saved);
    }
    return () => {
      editor.current.mounted = false;
      const { text: value, changed: dirty } = latest.current;
      if (dirty || (notesSaves.pending && notesSaves.pending.value !== value)) {
        void acknowledge(value, notesSaves.save(value), true);
      }
      notesSaves.detach();
    };
  }, [acknowledge, notesSaves]);

  return (
    <div className="px-4 py-3">
      <textarea
        className={cx(textareaClass, "min-h-32")}
        rows={5}
        value={text}
        aria-label={t("settings-assistantsettings.about_me")}
        placeholder={t("settings-assistantsettings.about_placeholder")}
        onChange={(e) => setText(e.target.value)}
      />
      <div className="mt-2.5 flex flex-wrap items-center gap-2.5">
        <p className="min-w-0 flex-1 text-submeta leading-snug text-ink-3">
          {t("settings-assistantsettings.about_note")}
          {info.notes === undefined && original ? ` ${t("settings-assistantsettings.about_note_hub")}` : ""}
        </p>
        <div className="flex shrink-0 items-center gap-2">
          {changed && (
            <Button tone="quiet" disabled={busy} onClick={() => setText(base)}>
              {t("settings-assistantsettings.revert")}
            </Button>
          )}
          <Button tone="primary" busy={busy} disabled={!changed} onClick={() => void save()}>
            {t("common.save")}
          </Button>
        </div>
      </div>
    </div>
  );
}
