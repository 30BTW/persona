import { useState } from "react";
import { t } from "../../i18n";
import { api, enc, errorText } from "../../lib/api";
import { managerHeaderFor } from "../../lib/manager-choice";
import { useReadOnlyFile } from "../../lib/panel";
import { Button, cx, toast } from "../../ui/atoms";

type Choice = "tier" | "launcher";
type Target = { id: string; label: string };

const choiceClass = "border border-line-strong shadow-none enabled:hover:border-ink-3 aria-pressed:border-accent-ink aria-pressed:bg-accent-tint pointer-coarse:min-h-11";

export function HandoffActions({ todo, machine }: { todo: string; machine?: string }) {
  const readOnly = useReadOnlyFile();
  const [choice, setChoice] = useState<Choice>();
  const [choices, setChoices] = useState<Target[]>([]);
  const [loadingChoices, setLoadingChoices] = useState(false);
  const [target, setTarget] = useState("");
  const [busy, setBusy] = useState(false);
  const [operation, setOperation] = useState("");
  const [preview, setPreview] = useState("");
  const [error, setError] = useState("");
  const [done, setDone] = useState(false);
  if (readOnly) return null;

  const rerun = choice === "tier";
  const unavailable = t(rerun ? "chat-engine.rerun_unavailable" : "chat-engine.handoff_unavailable");
  const requested = t(rerun ? "chat-engine.rerun_requested" : "chat-engine.handoff_requested");
  const previewLabel = t(rerun ? "chat-engine.rerun_preview" : "chat-engine.handoff_preview");
  const confirmLabel = t(rerun ? "chat-engine.rerun_confirm" : "chat-engine.handoff_confirm");

  const choose = async (next: Choice) => {
    setChoice(next);
    setTarget("");
    setOperation("");
    setError("");
    setPreview("");
    setChoices([]);
    setLoadingChoices(true);
    try {
      const manager = managerHeaderFor(`/todos/${enc(todo)}`);
      if (next === "tier") {
        const { modelRoles } = await import("../../lib/model-profiles");
        const catalog = await modelRoles(manager);
        setChoices(Object.entries(catalog?.roles ?? {}).map(([id, role]) => ({
          id, label: `@${role.display_name?.replace(/^@/, "") || id}`,
        })));
      } else if (machine) {
        const { machineLaunchers } = await import("../../lib/launcher-models");
        const { launchers } = await machineLaunchers(machine, { purpose: "agent.new", manager });
        setChoices((launchers ?? []).map((launcher) => ({ id: launcher.name, label: launcher.display_name || launcher.name })));
      }
    } catch (err) {
      setError(errorText(err));
    } finally {
      setLoadingChoices(false);
    }
  };
  const submit = async () => {
    if (!target || !choice || busy) return;
    setBusy(true);
    setError("");
    const id = operation || crypto.randomUUID();
    setOperation(id);
    try {
      const result = await api<{ handoff?: { summary?: string; delivery_status?: string } }>(`/todos/${enc(todo)}/handoff`, {
        method: "POST",
        json: {
          operation_id: id, [choice]: target,
          ...(rerun ? { rerun: true } : machine && { machine }),
          ...(!preview && { preview: true }),
        },
      });
      if (preview) {
        setDone(true);
        toast(requested);
      } else {
        const summary = result.handoff?.summary;
        if (!summary) throw new Error(unavailable);
        setPreview(summary);
      }
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };
  if (done) return <p role="status" className="mt-2 text-label text-ink-2">{requested}</p>;
  return (
    <div className="mt-3 flex flex-col gap-2 border-t border-line pt-3" data-handoff-actions>
      <div className="flex flex-wrap gap-2">
        <Button className={choiceClass} icon="retry" busy={choice === "tier" && loadingChoices}
          aria-pressed={choice === "tier"} disabled={busy || loadingChoices} onClick={() => void choose("tier")}>
          {t("chat-engine.handoff_choose_role")}
        </Button>
        <Button className={choiceClass} icon="arrowRight" busy={choice === "launcher" && loadingChoices}
          aria-pressed={choice === "launcher"} disabled={busy || loadingChoices || !machine} onClick={() => void choose("launcher")}>
          {t("chat-engine.handoff_choose_engine")}
        </Button>
      </div>
      {choice && (
        <div className={cx("flex flex-wrap gap-2 rounded-control border border-line p-2", preview ? "flex-col items-start" : "items-center")}>
          <select aria-label={t(rerun ? "chat-engine.rerun_select_role" : "chat-engine.handoff_choose_engine")}
            className="min-w-0 max-w-full rounded-control border border-line-strong bg-page p-2 text-sm text-ink [@media(pointer:coarse)]:min-h-11"
            value={target} disabled={busy || choices.length === 0} onChange={(event) => {
              setTarget(event.target.value);
              setPreview("");
              setOperation("");
              setError("");
            }}>
            <option value="">{loadingChoices ? t("chat-fulltext.loading") : choices.length ? t(rerun ? "chat-engine.rerun_select_role" : "chat-engine.handoff_select_target") : unavailable}</option>
            {choices.map(({ id, label }) => <option key={id} value={id}>{label}</option>)}
          </select>
          {preview && <pre className="max-h-40 w-full overflow-y-auto whitespace-pre-wrap rounded-control bg-page p-2 font-sans text-meta text-ink-2 [overflow-wrap:anywhere]">{preview}</pre>}
          <Button className="touch-hit" size="sm" tone={preview ? "primary" : "secondary"} disabled={!target || busy} onClick={() => void submit()}>
            {busy ? t("chat-fulltext.loading") : preview ? confirmLabel : previewLabel}
          </Button>
        </div>
      )}
      {error && <p role="alert" className="break-words text-label text-red">{error}</p>}
    </div>
  );
}
