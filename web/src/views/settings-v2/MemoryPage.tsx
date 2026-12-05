// Settings v2 Memory page (#23508):
// Consolidates editable memory cards, automatic memory preferences (dreaming,
// standing memory budget, task lessons), saved prompts, skills, and direction notes
// with crisp L2 headings and zero fragmented single-switch cards.
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { moduleOn, useModuleStates } from "../../core/module-host";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { memoryEntries, type MemoryEntry, type MemoryFile } from "../../lib/memory";
import { refreshAssistant } from "../../lib/store";
import { Loading, toast } from "../../ui/atoms";
import { MemoryDialog, MemoryRow } from "../settings/AssistantMemory";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { DirectionNotes, directionNotesDeps } from "../settings/DirectionNotes";
import { SavedPrompts } from "../settings/SavedPrompts";
import { Group, Row, RowFailed, settingsFieldClass, Switch } from "../settings/SettingsParts";
import { SkillsGroup } from "../settings/Skills";

const STANDING_MEMORY_BYTES = [4096, 8192, 16384] as const;

interface MemoryProfileState {
  manager?: string;
  memory_dreaming?: boolean;
  memory_extension_standing_bytes?: number;
  task_lessons?: boolean;
  tasks_kernel?: boolean;
}

export interface MemoryPageProps {
  manager?: string;
  onOpenPermissions: () => void;
}

export function MemoryPage({ manager, onOpenPermissions }: MemoryPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <MemoryPageInner
          key={JSON.stringify([target, owner])}
          manager={target}
          onOpenPermissions={onOpenPermissions}
        />
      )}
    </ConfigurationManager>
  );
}

function MemoryPageInner({
  manager,
  onOpenPermissions,
}: {
  manager: string;
  onOpenPermissions: () => void;
}) {
  useModuleStates();
  const [info, setInfo] = useState<MemoryProfileState | null>(null);
  const [files, setFiles] = useState<MemoryFile[] | null>(null);
  const [memoryError, setMemoryError] = useState("");
  const [open, setOpen] = useState<MemoryEntry | null>(null);
  const [dreamingBusy, setDreamingBusy] = useState(false);
  const [standingBusy, setStandingBusy] = useState(false);
  const [lessonsBusy, setLessonsBusy] = useState(false);
  const profileAbort = useRef<AbortController | null>(null);
  const memoryAbort = useRef<AbortController | null>(null);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager },
      }),
    [manager],
  );

  const [directionNotes] = useState(() => directionNotesDeps(scopedApi));

  const loadProfile = useCallback(() => {
    profileAbort.current?.abort();
    const ac = new AbortController();
    profileAbort.current = ac;
    scopedApi<MemoryProfileState>("/assistant", { signal: ac.signal }).then(
      (r) => {
        if (!ac.signal.aborted) setInfo(r);
      },
      () => {
        // Optional memory preference fields stay omitted if the hub does not expose them.
      },
    );
  }, [scopedApi]);

  const loadMemory = useCallback(async () => {
    memoryAbort.current?.abort();
    const ac = new AbortController();
    memoryAbort.current = ac;
    try {
      const r = await scopedApi<{ files?: MemoryFile[] }>("/assistant/memory?view=cards", { signal: ac.signal });
      if (ac.signal.aborted) return;
      setFiles(r.files ?? []);
      setMemoryError("");
    } catch (e) {
      if (ac.signal.aborted || isAbort(e)) return;
      setMemoryError(errorText(e));
      setFiles((cur) => cur ?? []);
    }
  }, [scopedApi]);

  useEffect(() => {
    loadProfile();
    void loadMemory();
    return () => {
      profileAbort.current?.abort();
      memoryAbort.current?.abort();
    };
  }, [loadProfile, loadMemory]);

  const setMemoryDreaming = async (on: boolean) => {
    setDreamingBusy(true);
    setInfo((cur) => (cur ? { ...cur, memory_dreaming: on } : cur));
    try {
      const r = await scopedApi<MemoryProfileState>("/assistant", { method: "PUT", json: { memory_dreaming: on } });
      if ((r.manager && r.manager !== manager) || r.memory_dreaming !== on) {
        throw new Error(t("settings-assistantsettings.memory_dreaming_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, memory_dreaming: r.memory_dreaming } : cur));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      setInfo((cur) => (cur ? { ...cur, memory_dreaming: !on } : cur));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setDreamingBusy(false);
    }
  };

  const setStandingBytes = async (bytes: number) => {
    setStandingBusy(true);
    try {
      const r = await scopedApi<MemoryProfileState>("/assistant", {
        method: "PUT",
        json: { memory_extension_standing_bytes: bytes },
      });
      if ((r.manager && r.manager !== manager) || r.memory_extension_standing_bytes !== bytes) {
        throw new Error(t("settings-assistantsettings.standing_memory_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, memory_extension_standing_bytes: r.memory_extension_standing_bytes } : cur));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setStandingBusy(false);
    }
  };

  const setTaskLessons = async (on: boolean) => {
    setLessonsBusy(true);
    setInfo((cur) => (cur ? { ...cur, task_lessons: on } : cur));
    try {
      const r = await scopedApi<MemoryProfileState>("/assistant", { method: "PUT", json: { task_lessons: on } });
      setInfo((cur) => (cur ? { ...cur, task_lessons: r.task_lessons ?? on } : cur));
    } catch (e) {
      setInfo((cur) => (cur ? { ...cur, task_lessons: !on } : cur));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setLessonsBusy(false);
    }
  };

  const entries = useMemo(() => memoryEntries(files ?? []), [files]);
  const readOnly = Boolean(info?.manager && info.manager !== manager);
  const hasMemoryOptions =
    typeof info?.memory_dreaming === "boolean" ||
    typeof info?.memory_extension_standing_bytes === "number" ||
    typeof info?.task_lessons === "boolean";
  const hideDirections = info?.tasks_kernel === true && moduleOn("task-workspace");

  return (
    <>
      <Group
        anchor="memory-files"
        title={t("settings-assistantsettings.memory")}
        right={
          files && entries.length > 0 ? (
            <span className="text-submeta text-ink-3 tabular-nums">
              {t("settings-assistantsettings.memory_count", { count: entries.length })}
            </span>
          ) : undefined
        }
      >
        {files === null ? (
          <div className="px-4 py-4">
            <Loading />
          </div>
        ) : memoryError && entries.length === 0 ? (
          <RowFailed
            text={t("settings-assistantsettings.memory_load_failed", { error: memoryError })}
            retry={t("settings-assistantsettings.retry")}
            onRetry={() => void loadMemory()}
          />
        ) : entries.length === 0 ? (
          <p className="px-4 py-3.5 text-label leading-relaxed text-ink-3">
            {t("settings-assistantsettings.memory_empty")}
          </p>
        ) : (
          entries.map((entry) => <MemoryRow key={entry.file.name} e={entry} onOpen={() => setOpen(entry)} />)
        )}
      </Group>

      {hasMemoryOptions && info && (
        <Group anchor="memory-dreaming" title={t("settings-v2.section_memory_curation")}>
          {typeof info.memory_dreaming === "boolean" && (
            <Row
              anchor="memory-dreaming-switch"
              label={t("settings-assistantsettings.memory_dreaming")}
              hint={t("settings-assistantsettings.memory_dreaming_hint")}
              wrapHint
            >
              <Switch
                on={info.memory_dreaming}
                disabled={dreamingBusy || readOnly}
                onChange={(on) => void setMemoryDreaming(on)}
                label={t("settings-assistantsettings.memory_dreaming")}
              />
            </Row>
          )}
          {typeof info.memory_extension_standing_bytes === "number" && (
            <Row
              anchor="standing-memory"
              label={t("settings-assistantsettings.standing_memory")}
              hint={t("settings-assistantsettings.standing_memory_hint")}
              wrapHint
              stackOnNarrow
            >
              <select
                aria-label={t("settings-assistantsettings.standing_memory")}
                value={String(info.memory_extension_standing_bytes)}
                disabled={standingBusy || readOnly}
                className={settingsFieldClass}
                onChange={(e) => void setStandingBytes(Number(e.target.value))}
              >
                {!(STANDING_MEMORY_BYTES as readonly number[]).includes(info.memory_extension_standing_bytes) && (
                  <option value={String(info.memory_extension_standing_bytes)} disabled>
                    {info.memory_extension_standing_bytes}
                  </option>
                )}
                {STANDING_MEMORY_BYTES.map((bytes) => (
                  <option key={bytes} value={String(bytes)}>
                    {t(`settings-assistantsettings.standing_memory_${bytes / 1024}kb`)}
                  </option>
                ))}
              </select>
            </Row>
          )}
          {typeof info.task_lessons === "boolean" && (
            <Row
              anchor="task-lessons"
              label={t("settings-assistantsettings.task_lessons")}
              hint={t("settings-assistantsettings.task_lessons_hint")}
              wrapHint
            >
              <Switch
                on={info.task_lessons}
                disabled={lessonsBusy || readOnly}
                onChange={(on) => void setTaskLessons(on)}
                label={t("settings-assistantsettings.task_lessons")}
              />
            </Row>
          )}
        </Group>
      )}

      <SavedPrompts />

      <SkillsGroup manager={manager} />

      {!hideDirections && <DirectionNotes deps={directionNotes} onOpenPermissions={onOpenPermissions} />}

      {open && (
        <MemoryDialog
          scopedApi={scopedApi}
          key={open.file.name}
          entry={open}
          onClose={() => setOpen(null)}
          onChanged={() => void loadMemory()}
        />
      )}
    </>
  );
}
