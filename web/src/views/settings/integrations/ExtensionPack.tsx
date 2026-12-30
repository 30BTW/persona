import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../../lib/api";
import type { InstalledPackMember } from "../../../lib/extension-discover";
import { uninstallExtension, type PackMemberStatus } from "../../../lib/extension-market";
import { dependentError, partialUninstall, type Dependent, type PackMember, type PartialUninstall } from "../../../lib/extension-model";
import { extensionDetail, listExtensionsInfo } from "../../../lib/extensions";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { Button, cx, Dialog, Pill, toast } from "../../../ui/atoms";
import { Row } from "../SettingsParts";

const BODY = "text-tree-row leading-relaxed text-ink-2";
const noNames: ReadonlyMap<string, string> = new Map();
const noMembers: ReadonlyMap<string, InstalledPackMember> = new Map();

export interface InstalledMembersState {
  members: ReadonlyMap<string, InstalledPackMember>;
  loaded: boolean;
}

const unloadedMembers: InstalledMembersState = { members: noMembers, loaded: false };

const PACK_MEMBER_STATUS_META: Record<PackMemberStatus, { key: string; tone?: "accent" | "green" }> = {
  install: { key: "settings-extensionmarket.pack_member_install", tone: "accent" },
  upgrade: { key: "settings-extensionmarket.pack_member_upgrade", tone: "accent" },
  installed: { key: "settings-extensionmarket.pack_member_installed", tone: "green" },
  disabled: { key: "settings-extensionmarket.pack_member_disabled" },
};

/** Resolve a pack's installed members (name, enabled, status) within the assistant that owns the page or dialog. */
export function useInstalledMembers(active: boolean, client: ScopedAssistantClient): InstalledMembersState {
  const [result, setResult] = useState<{ key: string; members: ReadonlyMap<string, InstalledPackMember> }>();
  useEffect(() => {
    if (!active) return;
    let current = true;
    void listExtensionsInfo(undefined, client).then(
      ({ extensions }) => {
        if (current) {
          setResult({
            key: client.key,
            members: new Map(extensions.map(({ id, name, enabled, status }) => [id, { id, name, enabled, status }])),
          });
        }
      },
      () => {
        if (current) {
          setResult((prev) => (prev?.key === client.key ? undefined : prev));
        }
      },
    );
    return () => { current = false; };
  }, [active, client]);
  return useMemo(
    () => (active && result?.key === client.key ? { members: result.members, loaded: true } : unloadedMembers),
    [active, client.key, result],
  );
}

/** Resolve a pack's installed names within the assistant that owns the page or dialog. */
export function useInstalledNames(active: boolean, client: ScopedAssistantClient): ReadonlyMap<string, string> {
  const { members } = useInstalledMembers(active, client);
  return useMemo(() => {
    if (members.size === 0) return noNames;
    return new Map([...members.entries()].map(([id, member]) => [id, member.name]));
  }, [members]);
}

/** A pack member's row: its name when known, its id beside the market as the hint (only the id when the name isn't known). */
export function PackMemberRow({ member, name, mono, status }: { member: PackMember; name?: string; mono?: boolean; status?: PackMemberStatus }) {
  const badge = status ? PACK_MEMBER_STATUS_META[status] : null;
  return (
    <Row label={name || member.id} hint={[name ? member.id : "", member.market ?? ""].filter(Boolean).join(" · ") || undefined} mono={mono && !badge}>
      {member.version ? <span className={mono ? "font-mono" : undefined}>{member.version}</span> : null}
      {badge && (
        <Pill size="sm" tone={badge.tone} data-pack-member-status={status}>
          {t(badge.key)}
        </Pill>
      )}
    </Row>
  );
}

/** What turning an extension off or uninstalling it takes away besides its own entries, in the hub's words (turn_off_warnings: the
 * Lark bot's tokens), as caution lines in its confirmation. Nothing when the hub says nothing. */
export function TurnOffWarnings({ warnings, first }: { warnings?: string[]; first?: boolean }) {
  if (!warnings?.length) return null;
  return (
    <ul data-turn-off-warnings className={cx(first ? "" : "mt-3", "space-y-2")}>
      {warnings.map((w, i) => <li key={i} className="rounded-control bg-orange-tint px-3 py-2 text-label leading-relaxed break-words text-orange">{w}</li>)}
    </ul>
  );
}

interface UninstallState {
  scope: string;
  members: boolean;
  packMembers: PackMember[] | undefined;
  offWarnings: string[] | undefined;
  detailError?: string;
  keepDataReason?: string;
  partial: PartialUninstall | null;
  dependents: Dependent[] | null;
  cascade: boolean;
  keep: boolean;
  busy: boolean;
  error: string;
  warnings: string[] | null;
}

const initialUninstallState = (
  scope: string,
  pack: PackMember[] | undefined,
  turnOffWarnings: string[] | undefined,
): UninstallState => ({
  scope,
  members: false,
  packMembers: pack,
  offWarnings: pack ? turnOffWarnings : undefined,
  partial: null,
  dependents: null,
  cascade: false,
  keep: true,
  busy: false,
  error: "",
  warnings: null,
});

/** Uninstalling an extension a market installed; its data can stay for a later install. */
export function UninstallDialog({ id, name, version, pack, turnOffWarnings, keepDataReason, client, onClose, onDone }: {
  id: string; name: string; version?: string; pack?: PackMember[];
  /** The detail's turn_off_warnings when the caller has it; read from the detail otherwise. */
  turnOffWarnings?: string[];
  keepDataReason?: string;
  client: ScopedAssistantClient; onClose: () => void; onDone: () => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([owner, client.key, id]);
  const [state, setState] = useState<UninstallState>(() => initialUninstallState(scopeKey, pack, turnOffWarnings));
  const active = state.scope === scopeKey ? state : initialUninstallState(scopeKey, pack, turnOffWarnings);
  if (state.scope !== scopeKey) {
    setState(active);
  }
  const { members, packMembers, offWarnings, partial, dependents, cascade, keep, busy, error, warnings } = active;

  const detailReady = offWarnings !== undefined;
  const keepReason = keepDataReason ?? active.keepDataReason;
  const mountedRef = useRef(true);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const detailSeqRef = useRef(0);
  const callbacksRef = useRef({ onClose, onDone });
  callbacksRef.current = { onClose, onDone };

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
      detailSeqRef.current += 1;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      busyRef.current = false;
      detailSeqRef.current += 1;
    }
  }, [scopeKey]);

  const patch = (next: Partial<UninstallState>) => {
    setState((cur) => ({
      ...(cur.scope === scopeKey ? cur : initialUninstallState(scopeKey, pack, turnOffWarnings)),
      ...next,
    }));
  };

  const readDetail = useCallback(() => {
    if (pack && turnOffWarnings) return;
    const reqOwner = credentialOwner();
    if (reqOwner !== owner) return;
    const reqEpoch = scopeEpochRef.current;
    const reqSeq = ++detailSeqRef.current;
    const finish = (next: Partial<UninstallState>) => {
      if (
        !mountedRef.current ||
        prevScopeRef.current !== scopeKey ||
        scopeEpochRef.current !== reqEpoch ||
        detailSeqRef.current !== reqSeq ||
        credentialOwner() !== reqOwner
      ) return;
      setState((cur) => cur.scope === scopeKey ? { ...cur, ...next } : cur);
    };
    void extensionDetail(id, undefined, client).then((d) => finish({
      packMembers: pack ?? d.extension_pack,
      offWarnings: turnOffWarnings ?? d.turn_off_warnings ?? [],
      keepDataReason: d.keep_data_reason,
    }), (err: unknown) => finish({ detailError: errorText(err) }));
  }, [id, pack, turnOffWarnings, client, owner, scopeKey]);

  useEffect(readDetail, [readDetail]);

  // A pack's members by the names they're installed under (#4072); one not installed keeps its id.
  const names = useInstalledNames(!!packMembers?.length, client);
  const named = (ids: string[]) => ids.map((itemId) => names.get(itemId) || itemId).join(t("settings-extensionmarket.list_separator"));

  const go = async () => {
    const reqOwner = credentialOwner();
    const reqScope = scopeKey;
    if (!detailReady || busyRef.current || busy || warnings || reqOwner !== owner || prevScopeRef.current !== reqScope) return;
    const reqEpoch = scopeEpochRef.current;
    const reqId = id;
    const reqName = name;
    const reqClient = client;
    const reqKeep = Boolean(keepReason) || keep;
    const reqCascade = cascade;
    const reqMembers = members;
    busyRef.current = true;
    patch({ busy: true, error: "", partial: null });
    const isSameScope = () => scopeEpochRef.current === reqEpoch && credentialOwner() === reqOwner;
    const isLocalCurrent = () => mountedRef.current && prevScopeRef.current === reqScope && isSameScope();
    try {
      const result = await uninstallExtension(reqId, reqKeep, reqCascade, reqMembers, reqClient);
      if (!isSameScope()) return;
      if (result.warnings?.length) {
        if (isLocalCurrent()) {
          setState((cur) => (cur.scope === reqScope ? { ...cur, warnings: result.warnings ?? null, dependents: null, busy: false } : cur));
        } else {
          callbacksRef.current.onDone();
        }
      } else {
        if (isLocalCurrent()) {
          toast(t("settings-extensionmarket.uninstalled", { name: reqName }), "ok");
        }
        // Local unmount is not a scope switch: still reconcile parent list/detail via onDone().
        callbacksRef.current.onDone();
      }
    } catch (e) {
      if (isLocalCurrent()) {
        const deps = dependentError(e);
        const part = partialUninstall(e);
        setState((cur) => {
          if (cur.scope !== reqScope) return cur;
          return {
            ...cur,
            dependents: deps ?? cur.dependents,
            cascade: deps ? false : cur.cascade,
            partial: part ?? null,
            error: part ? "" : errorText(e),
          };
        });
      }
    } finally {
      if (prevScopeRef.current === reqScope && isSameScope()) {
        busyRef.current = false;
      }
      if (isLocalCurrent()) {
        setState((cur) => (cur.scope === reqScope && cur.busy ? { ...cur, busy: false } : cur));
      }
    }
  };
  return (
    <Dialog
      open
      onClose={() => !busy && !busyRef.current && (warnings ? onDone() : onClose())}
      width={440}
      title={t(warnings ? "settings-extensionmarket.uninstalled" : "settings-extensionmarket.uninstall_title", { name })}
      footer={
        warnings ? <Button tone="primary" onClick={onDone}>{t("ui-atoms.close")}</Button> : <>
          <Button tone="quiet" onClick={onClose} disabled={busy}>
            {t("common.cancel")}
          </Button>
          <Button tone="danger" busy={busy} disabled={!detailReady || (!!dependents && !cascade)} onClick={() => void go()}>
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
      {!detailReady ? active.detailError ? (
        <div role="alert" className="mt-3 space-y-2">
          <p className="text-label break-words text-red">{t("settings-extensionmarket.refresh_failed", { name, error: active.detailError })}</p>
          <Button onClick={() => { patch({ detailError: undefined }); readDetail(); }}>{t("settings-extensionmarket.retry")}</Button>
        </div>
      ) : <p role="status" className="mt-3 text-label text-ink-3">{t("common.loading")}</p> : <>
      <TurnOffWarnings warnings={offWarnings} />
      {/* The choices, one row each in one box (#4072): keep the data, and for a pack its members too. */}
      <div className="mt-3 divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
        {keepReason ? (
          <p className="bg-orange-tint px-3 py-2 text-label leading-relaxed text-orange">{keepReason}</p>
        ) : (
          <UninstallChoice checked={keep} onChange={(next) => patch({ keep: next })} title={t("settings-extensionmarket.keep_data")} hint={t("settings-extensionmarket.keep_data_hint")} />
        )}
        {!!packMembers?.length && <UninstallChoice checked={members} onChange={(on) => patch({ members: on, cascade: false, dependents: null })}
          title={t("settings-extensionmarket.uninstall_members_title")} hint={t("settings-extensionmarket.uninstall_members_hint", { names: named(packMembers.map((p) => p.id)) })} />}
      </div>
      </>}
      {dependents && <label className="mt-3 flex items-start gap-2.5 text-ink-2"><input type="checkbox" className="mt-0.5 accent-[var(--accent)]" checked={cascade} onChange={(e) => patch({ cascade: e.target.checked })} />{t("settings-extensionmarket.disable_dependents", { names: dependents.map((d) => d.name).join(t("settings-extensionmarket.list_separator")) })}</label>}
      {error && <p className="mt-2 rounded-[8px] bg-red-tint px-3 py-2 text-label break-words text-red">{t("settings-extensionmarket.not_uninstalled", { error })}</p>}
      {partial && <div role="alert" data-partial-uninstall className="mt-2 rounded-[8px] bg-orange-tint px-3 py-2.5 text-label leading-relaxed break-words text-orange">
        <p className="font-medium">{t("settings-extensionmarket.partial_title")}</p>
        <p className="mt-1">{t("settings-extensionmarket.partial_body", { name })}</p>
        <ul className="mt-1.5 space-y-1">
          {!!partial.removed.length && <li>{t("settings-extensionmarket.partial_removed", { names: named(partial.removed) })}</li>}
          {!!partial.failed.length && <li>{t("settings-extensionmarket.partial_failed", { names: partial.failed.map(({ id: memberId, error: memberError }) => {
            const memberName = names.get(memberId) || memberId;
            return memberError ? t("settings-extensionmarket.partial_failed_item", { name: memberName, error: memberError }) : memberName;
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
        <span className="block text-tree-row font-medium text-ink">{title}</span>
        <span className="mt-0.5 block text-submeta leading-relaxed break-words text-ink-3">{hint}</span>
      </span>
    </label>
  );
}
