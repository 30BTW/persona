import { useEffect, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { uninstallExtension } from "../../../lib/extension-market";
import { dependentError, partialUninstall, type Dependent, type PackMember, type PartialUninstall } from "../../../lib/extension-model";
import { extensionDetail, listExtensionsInfo } from "../../../lib/extensions";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { Button, Dialog, toast } from "../../../ui/atoms";
import { Row } from "../SettingsParts";

const BODY = "text-[12.5px] leading-relaxed text-ink-2";
const noNames: ReadonlyMap<string, string> = new Map();

/** Resolve a pack's installed names within the assistant that owns the page or dialog. */
export function useInstalledNames(active: boolean, client: ScopedAssistantClient): ReadonlyMap<string, string> {
  const [result, setResult] = useState<{ key: string; names: ReadonlyMap<string, string> }>();
  useEffect(() => {
    if (!active) return;
    let current = true;
    void listExtensionsInfo(undefined, client).then(({ extensions }) => {
      if (current) setResult({ key: client.key, names: new Map(extensions.map(({ id, name }) => [id, name])) });
    }, () => {});
    return () => { current = false; };
  }, [active, client]);
  return active && result?.key === client.key ? result.names : noNames;
}

/** A pack member's row: its name when known, its id beside the market as the hint (only the id when the name isn't known). */
export function PackMemberRow({ member, name, mono }: { member: PackMember; name?: string; mono?: boolean }) {
  return <Row label={name || member.id} hint={[name ? member.id : "", member.market ?? ""].filter(Boolean).join(" · ") || undefined} mono={mono}>{member.version || ""}</Row>;
}

/** Uninstalling an extension a market installed; its data can stay for a later install. */
export function UninstallDialog({ id, name, version, pack, client, onClose, onDone }: {
  id: string; name: string; version?: string; pack?: PackMember[]; client: ScopedAssistantClient; onClose: () => void; onDone: () => void;
}) {
  const [members, setMembers] = useState(false);
  const [packMembers, setPackMembers] = useState(pack);
  useEffect(() => { if (!pack) void extensionDetail(id, undefined, client).then((d) => setPackMembers(d.extension_pack), () => {}); }, [id, pack, client]);
  // A pack's members by the names they're installed under (#4072); one not installed keeps its id.
  const names = useInstalledNames(!!packMembers?.length, client);
  const named = (ids: string[]) => ids.map((id) => names.get(id) || id).join(t("settings-extensionmarket.list_separator"));
  // Uninstalled part way: which members went, which didn't and why, which weren't tried. Uninstall tries again.
  const [partial, setPartial] = useState<PartialUninstall | null>(null);
  const [dependents, setDependents] = useState<Dependent[] | null>(null);
  const [cascade, setCascade] = useState(false);
  const [keep, setKeep] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [warnings, setWarnings] = useState<string[] | null>(null);
  const go = async () => {
    if (busy || warnings) return;
    setBusy(true);
    setError("");
    setPartial(null);
    try {
      const result = await uninstallExtension(id, keep, cascade, members, client);
      if (result.warnings?.length) setWarnings(result.warnings);
      else {
        toast(t("settings-extensionmarket.uninstalled", { name }), "ok");
        onDone();
      }
    } catch (e) {
      const deps = dependentError(e);
      if (deps) { setDependents(deps); setCascade(false); }
      const part = partialUninstall(e);
      if (part) setPartial(part);
      else setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onClose={() => !busy && (warnings ? onDone() : onClose())}
      width={440}
      title={t(warnings ? "settings-extensionmarket.uninstalled" : "settings-extensionmarket.uninstall_title", { name })}
      footer={
        warnings ? <Button tone="primary" onClick={onDone}>{t("ui-atoms.close")}</Button> : <>
          <Button tone="quiet" onClick={onClose} disabled={busy}>
            {t("common.cancel")}
          </Button>
          <Button tone="danger" busy={busy} disabled={!!dependents && !cascade} onClick={() => void go()}>
            {t("settings-extensionmarket.uninstall")}
          </Button>
        </>
      }
    >
      {warnings ? <div role="status" className={BODY}>
        <p>{t("settings-extensionmarket.uninstalled_warnings")}</p>
        <ul className="mt-3 space-y-2">
          {warnings.map((warning, index) => <li key={index} className="rounded-control bg-orange-tint px-3 py-2 whitespace-pre-wrap break-all text-orange">{warning}</li>)}
        </ul>
      </div> : <>
      {version && <Row label={t("settings-extensions.version")} mono wrapValue>{version}</Row>}
      <p className={BODY}>{t("settings-extensionmarket.uninstall_body")}</p>
      {/* The choices, one row each in one box (#4072): keep the data, and for a pack its members too. */}
      <div className="mt-3 divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
        <UninstallChoice checked={keep} onChange={setKeep} title={t("settings-extensionmarket.keep_data")} hint={t("settings-extensionmarket.keep_data_hint")} />
        {!!packMembers?.length && <UninstallChoice checked={members} onChange={(on) => { setMembers(on); setCascade(false); setDependents(null); }}
          title={t("settings-extensionmarket.uninstall_members_title")} hint={t("settings-extensionmarket.uninstall_members_hint", { names: named(packMembers.map((p) => p.id)) })} />}
      </div>
      {dependents && <label className="mt-3 flex items-start gap-2.5 text-ink-2"><input type="checkbox" className="mt-0.5 accent-[var(--accent)]" checked={cascade} onChange={(e) => setCascade(e.target.checked)} />{t("settings-extensionmarket.disable_dependents", { names: dependents.map((d) => d.name).join(t("settings-extensionmarket.list_separator")) })}</label>}
      {error && <p className="mt-2 rounded-[8px] bg-red-tint px-3 py-2 text-[12px] break-words text-red">{t("settings-extensionmarket.not_uninstalled", { error })}</p>}
      {partial && <div role="alert" data-partial-uninstall className="mt-2 rounded-[8px] bg-orange-tint px-3 py-2.5 text-[12px] leading-relaxed break-words text-orange">
        <p className="font-medium">{t("settings-extensionmarket.partial_title")}</p>
        <p className="mt-1">{t("settings-extensionmarket.partial_body", { name })}</p>
        <ul className="mt-1.5 space-y-1">
          {!!partial.removed.length && <li>{t("settings-extensionmarket.partial_removed", { names: named(partial.removed) })}</li>}
          {!!partial.failed.length && <li>{t("settings-extensionmarket.partial_failed", { names: partial.failed.map(({ id, error }) => {
            const name = names.get(id) || id;
            return error ? t("settings-extensionmarket.partial_failed_item", { name, error }) : name;
          }).join(t("settings-extensionmarket.list_separator")) })}</li>}
          {!!partial.remaining.length && <li>{t("settings-extensionmarket.partial_remaining", { names: named(partial.remaining) })}</li>}
        </ul>
      </div>}
      </>}
    </Dialog>
  );
}

/** One of the uninstall dialog's choices: a checkbox, its title and what it means. */
function UninstallChoice({ checked, onChange, title, hint }: { checked: boolean; onChange: (on: boolean) => void; title: string; hint: string }) {
  return (
    <label className="flex cursor-pointer items-start gap-2.5 px-3 py-2.5">
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} className="mt-0.5 size-3.5 shrink-0 accent-[var(--accent)]" />
      <span className="min-w-0">
        <span className="block text-[12.5px] font-medium text-ink">{title}</span>
        <span className="mt-0.5 block text-[11.5px] leading-relaxed break-words text-ink-3">{hint}</span>
      </span>
    </label>
  );
}
