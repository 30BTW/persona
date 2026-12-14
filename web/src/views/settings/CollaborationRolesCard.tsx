// Settings › Models › Collaboration roles (Labs: collaboration_roles): the capability-driven role catalog a task
// pipeline's stages resolve to. Built-in roles can be edited or reset; any @slug can be added. Hidden, and silent,
// while the Labs switch is off.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import {
  readCollaborationRoles, writeCollaborationRoles,
  type CollaborationRole, type CollaborationRoleConfig, type RoleStageContract, type RoleStageKind,
} from "../../lib/role-pipeline";
import { getState, useStore } from "../../lib/store";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, settingsFieldClass, settingsInputClass } from "./SettingsParts";

const KINDS: RoleStageKind[] = ["investigate", "design", "implement", "verify", "review", "custom"];
const CONTRACTS: (keyof RoleStageContract)[] = ["artifact", "commit", "verdict", "summary"];
const SLUG = /^@[a-z][a-z0-9-]{0,31}$/;

/** The four built-in roles ship in every UI language; a configured role keeps the wording its owner wrote. */
const BUILTIN_PURPOSE: Record<string, string> = {
  "@codeinsight": "role-pipeline.default_purpose_codeinsight",
  "@dev": "role-pipeline.default_purpose_dev",
  "@fast": "role-pipeline.default_purpose_fast",
  "@review": "role-pipeline.default_purpose_review",
};
function rolePurpose(role: CollaborationRole, configured: boolean): string {
  const key = configured ? "" : BUILTIN_PURPOSE[role.role];
  return key ? t(key) : role.purpose;
}

/** The editor's controlled fields: a resolved role or a fresh one. */
type Draft = CollaborationRoleConfig;

const draftOf = (role: CollaborationRole): Draft => ({
  role: role.role, name: role.name, purpose: role.purpose, avoid: role.avoid,
  capability: role.capability, runtime: role.runtime, model: role.model,
  delegation_mode: role.delegation_mode, readonly: role.readonly, worktree: role.worktree,
  default_contract: role.default_contract,
});

const freshDraft = (): Draft => ({
  role: "@", name: "", purpose: "", capability: "custom", runtime: "claude", model: "",
  readonly: false, worktree: false, default_contract: { summary: true },
});

export function CollaborationRolesCard({ manager }: { manager?: string }) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  const [roles, setRoles] = useState<CollaborationRole[] | null>(null);
  const [configs, setConfigs] = useState<Draft[]>([]);
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    if (!on) { setRoles(null); setConfigs([]); setEditing(null); return; }
    let cancelled = false;
    setConfigs(getState().assistant?.collaboration_role_catalog ?? []);
    void readCollaborationRoles(manager).then((list) => { if (!cancelled) setRoles(list); }).catch(() => { if (!cancelled) setRoles([]); });
    return () => { cancelled = true; };
  }, [on, manager]);
  if (!on) return null;
  const list = roles ?? [];

  const save = async (next: Draft[]) => {
    setBusy(true); setError("");
    try {
      const saved = await writeCollaborationRoles(manager, next);
      setConfigs(next);
      setRoles(saved);
      setEditing(null); setDraft(null);
    } catch (e) {
      setError((e as Error).message || t("role-pipeline.catalog_save_failed"));
    } finally { setBusy(false); }
  };
  const current = draft?.role.trim().toLowerCase();
  const conflict = editing === "new" && list.some((r) => r.role === current);
  const submit = () => {
    if (!draft) return;
    const role = draft.role.trim().toLowerCase();
    if (!SLUG.test(role)) { setError(t("role-pipeline.catalog_error_slug")); return; }
    if (!draft.name.trim()) { setError(t("role-pipeline.catalog_error_name")); return; }
    if (conflict) { setError(t("role-pipeline.catalog_error_taken")); return; }
    const next = draftOfConfig({ ...draft, role, name: draft.name.trim() });
    const bySlug = new Map(configs.map((c) => [c.role, c]));
    bySlug.set(role, next);
    setDraft(next);
    void save([...bySlug.values()]);
  };
  const reset = (role: CollaborationRole) => {
    const bySlug = configs.filter((c) => c.role !== role.role);
    if (role.custom) setRoles(list.filter((r) => r.role !== role.role));
    setEditing(null); setDraft(null);
    void save(bySlug);
  };
  const custom = (role: CollaborationRole) => role.custom === true || configs.some((c) => c.role === role.role);
  return (
    <Group anchor="settings-collaboration-roles" title={t("role-pipeline.catalog_title")} footer={t("role-pipeline.catalog_footer")}>
      <div data-collaboration-roles className="divide-y divide-line">
        {list.map((role) => editing === role.role && draft ? (
          <RoleEditor key={role.role} draft={draft} editing role={role} busy={busy} conflict={false}
            onChange={setDraft} onCancel={() => { setEditing(null); setDraft(null); setError(""); }} onSave={submit}
            onReset={custom(role) ? () => reset(role) : undefined} remove={role.custom === true} />
        ) : (
          <div key={role.role} className="flex items-start gap-3 px-4 py-2.5">
            <span className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full border border-line bg-inset text-ink-3">
              <Icon name="person" size={13} />
            </span>
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="text-meta font-medium text-ink">{role.role}</span>
                <span className="text-meta text-ink-2">{role.name}</span>
                <span data-role-capability className="rounded-full border border-line px-1.5 py-px text-[10px] text-ink-3">{t(`role-pipeline.kind_${role.capability ?? role.kind}`)}</span>
                {custom(role) && <span data-role-custom className="rounded-full border border-accent/30 bg-accent-tint/40 px-1.5 py-px text-[10px] text-ink-2">{t("role-pipeline.custom_badge")}</span>}
              </div>
              <div className="mt-0.5 text-submeta leading-snug text-ink-3">{rolePurpose(role, custom(role))}{role.avoid ? ` · ${t("role-pipeline.avoid", { text: role.avoid })}` : ""}</div>
              <div className="mt-1 flex flex-wrap gap-1">
                {role.readonly && <span data-role-cap-pill="readonly" className="rounded-full border border-line bg-inset px-1.5 py-px text-[10px] text-ink-3">{t("role-pipeline.readonly")}</span>}
                {role.worktree && <span data-role-cap-pill="worktree" className="rounded-full border border-line bg-inset px-1.5 py-px text-[10px] text-ink-3">{t("role-pipeline.worktree")}</span>}
                {[role.default_contract?.artifact && t("role-pipeline.contract_artifact"), role.default_contract?.commit && t("role-pipeline.contract_commit"),
                  role.default_contract?.verdict && t("role-pipeline.contract_verdict"), role.default_contract?.summary && t("role-pipeline.contract_summary")].filter(Boolean).map((label) => (
                    <span key={String(label)} data-role-contract-pill className="rounded-full border border-line bg-inset px-1.5 py-px text-[10px] text-ink-3">{label}</span>
                  ))}
              </div>
            </div>
            <div className="flex shrink-0 items-start gap-2">
              <div className="text-right text-submeta text-ink-3">
                <div>{role.runtime}{role.model ? ` · ${role.model}` : ""}</div>
                {role.delegation_mode && <div>{role.delegation_mode}</div>}
              </div>
              <Button size="sm" tone="quiet" onClick={() => { setEditing(role.role); setDraft(draftOf(role)); setError(""); }}>{t("role-pipeline.catalog_edit")}</Button>
            </div>
          </div>
        ))}
        {editing === "new" && draft && (
          <RoleEditor draft={draft} editing={false} busy={busy} conflict={Boolean(conflict)}
            onChange={setDraft} onCancel={() => { setEditing(null); setDraft(null); setError(""); }} onSave={submit} />
        )}
        {roles === null ? (
          <div className="px-4 py-3 text-meta text-ink-3">{t("role-pipeline.loading")}</div>
        ) : editing === null && (
          <div className="flex items-center gap-2 px-4 py-2.5">
            <Button size="sm" tone="quiet" icon="plus" onClick={() => { setEditing("new"); setDraft(freshDraft()); setError(""); }}>{t("role-pipeline.catalog_add")}</Button>
            {error && <span role="alert" className="min-w-0 flex-1 text-submeta text-danger">{error}</span>}
          </div>
        )}
      </div>
    </Group>
  );
}

function draftOfConfig(d: Draft): Draft {
  const contract: RoleStageContract = {};
  for (const key of CONTRACTS) if (d.default_contract?.[key]) contract[key] = true;
  return {
    role: d.role.trim().toLowerCase(), name: d.name.trim(), purpose: d.purpose.trim(), avoid: d.avoid?.trim() || undefined,
    capability: d.capability, runtime: d.runtime?.trim() || undefined, model: d.model?.trim() || undefined,
    delegation_mode: d.delegation_mode?.trim() || undefined, readonly: d.readonly === true,
    worktree: d.readonly === true ? false : d.worktree === true, default_contract: contract,
  };
}

function RoleEditor({ draft, editing, role, busy, conflict, onChange, onCancel, onSave, onReset, remove = false }: {
  draft: Draft; editing: boolean; role?: CollaborationRole; busy: boolean; conflict: boolean;
  onChange: (d: Draft) => void; onCancel: () => void; onSave: () => void; onReset?: () => void; remove?: boolean;
}) {
  const set = (patch: Partial<Draft>) => onChange({ ...draft, ...patch });
  const contract = draft.default_contract ?? {};
  const commitBlocked = draft.readonly === true && !["review", "verify"].includes(draft.capability ?? "");
  const toggleContract = (key: keyof RoleStageContract) => {
    const next: RoleStageContract = { ...contract, [key]: !contract[key] };
    if (key === "commit" && next.commit && commitBlocked) return;
    set({ default_contract: next });
  };
  return (
    <div data-role-editor className="px-4 py-3">
      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
        <label className="flex flex-col gap-1 text-submeta text-ink-3">
          {t("role-pipeline.catalog_role_slug")}
          <input className={settingsInputClass} value={draft.role} disabled={editing}
            aria-invalid={conflict || undefined} onChange={(e) => set({ role: e.target.value })} />
        </label>
        <label className="flex flex-col gap-1 text-submeta text-ink-3">
          {t("role-pipeline.catalog_name")}
          <input className={settingsInputClass} value={draft.name} onChange={(e) => set({ name: e.target.value })} />
        </label>
        <label className="flex flex-col gap-1 text-submeta text-ink-3 sm:col-span-2">
          {t("role-pipeline.catalog_purpose")}
          <input className={settingsInputClass} value={draft.purpose} onChange={(e) => set({ purpose: e.target.value })} />
        </label>
        <label className="flex flex-col gap-1 text-submeta text-ink-3 sm:col-span-2">
          {t("role-pipeline.catalog_avoid")}
          <input className={settingsInputClass} value={draft.avoid ?? ""} onChange={(e) => set({ avoid: e.target.value })} />
        </label>
        <label className="flex flex-col gap-1 text-submeta text-ink-3">
          {t("role-pipeline.catalog_capability")}
          <select className={settingsFieldClass} value={draft.capability ?? "custom"} onChange={(e) => set({ capability: e.target.value as RoleStageKind })}>
            {KINDS.map((kind) => <option key={kind} value={kind}>{t(`role-pipeline.kind_${kind}`)}</option>)}
          </select>
        </label>
        <label className="flex flex-col gap-1 text-submeta text-ink-3">
          {t("role-pipeline.catalog_runtime")}
          <input className={settingsInputClass} value={draft.runtime ?? ""} onChange={(e) => set({ runtime: e.target.value })} />
        </label>
        <label className="flex flex-col gap-1 text-submeta text-ink-3">
          {t("role-pipeline.catalog_model")}
          <input className={settingsInputClass} value={draft.model ?? ""} onChange={(e) => set({ model: e.target.value })} />
        </label>
        <div className="flex items-end gap-3 pb-1">
          <label className="flex items-center gap-1.5 text-submeta text-ink-2">
            <input type="checkbox" checked={draft.readonly === true}
              onChange={(e) => set({ readonly: e.target.checked, worktree: e.target.checked ? false : draft.worktree })} />
            {t("role-pipeline.readonly")}
          </label>
          <label className="flex items-center gap-1.5 text-submeta text-ink-2">
            <input type="checkbox" checked={draft.worktree === true} disabled={draft.readonly === true}
              onChange={(e) => set({ worktree: e.target.checked })} />
            {t("role-pipeline.worktree")}
          </label>
        </div>
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-1.5">
        <span className="text-submeta text-ink-3">{t("role-pipeline.catalog_contract")}</span>
        {CONTRACTS.map((key) => {
          const disabled = key === "commit" && commitBlocked;
          return (
            <button key={key} type="button" aria-pressed={Boolean(contract[key])} disabled={disabled}
              onClick={() => toggleContract(key)}
              className={`rounded-full border px-1.5 py-px text-[10px] transition-colors disabled:opacity-40 ${
                contract[key] ? "border-accent/40 bg-accent-tint/50 text-ink" : "border-line bg-inset text-ink-3"}`}>
              {t(`role-pipeline.contract_${key}`)}
            </button>
          );
        })}
        {role && (role.custom || role.default_contract) && onReset && (
          <button type="button" onClick={onReset} className="ml-auto text-submeta text-ink-3 hover:text-ink">{t(remove ? "role-pipeline.catalog_remove" : "role-pipeline.catalog_reset")}</button>
        )}
      </div>
      {conflict && <p role="alert" className="mt-1 text-submeta text-danger">{t("role-pipeline.catalog_error_taken")}</p>}
      <div className="mt-3 flex items-center justify-end gap-2">
        <Button size="sm" tone="quiet" onClick={onCancel}>{t("common.cancel")}</Button>
        <Button size="sm" tone="primary" busy={busy} onClick={onSave}>{t("role-pipeline.catalog_save")}</Button>
      </div>
    </div>
  );
}
