import { Suspense, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { collaborationAgentName } from "../../lib/agent-kind";
import { ApiError, credentialOwner, errorText, getToken, invalidateInFlightGets, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import type { ModelProvider } from "../../lib/model-config";
import { resolvedModelDisplay, resolvedProviderDisplay } from "../../lib/model-config-execution";
import { deleteModelRole, MAX_MODEL_TIERS, modelRoles, saveModelRole, type ModelRole, type ModelRoles, type ModelRoleSaveInput } from "../../lib/model-profiles";
import { groupRoleSources, modelProviderAgent, roleLauncherSources, roleSourceLabels } from "../../lib/model-provider-labels";
import { effortTitle } from "../../lib/session-actions";
import { Button, Dialog, Loading, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const RoleEditor = lazyPage(() => import("./CollaborationRoleEditor").then((module) => module.CollaborationRoleEditor));

type EditorSession = { id: string; role?: ModelRole; revision: number; handles: string[]; configuredDefault?: boolean };
type Props = { manager: string; providers: ModelProvider[]; refresh: number; onChanged: () => void; onDispatchSupport: (supported: boolean) => void };

export function CollaborationRoles(props: Props) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return <RolesForOwner key={owner} owner={owner} {...props} />;
}

function RolesForOwner({ manager, owner, providers, refresh, onChanged, onDispatchSupport }: Props & { owner: string }) {
  const [catalog, setCatalog] = useState<ModelRoles | null>();
  const [editor, setEditor] = useState<EditorSession>();
  const [readError, setReadError] = useState("");
  const [writeError, setWriteError] = useState("");
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState(0);
  const rowId = useId();
  const read = useRef<AbortController>(null);
  const writing = useRef(false);
  const alive = useRef(false);
  const token = useRef(getToken()).current;
  const current = () => alive.current && credentialOwner() === owner;
  const providerById = useMemo(() => new Map(providers.map((provider) => [provider.id, provider])), [providers]);
  const sourceGroups = useMemo(() => groupRoleSources(roleLauncherSources(providers, "")), [providers]);
  const sourceLabels = useMemo(() => new Map([...sourceGroups].map(([agent, sources]) => [agent, roleSourceLabels(sources)])), [sourceGroups]);

  useLayoutEffect(() => {
    alive.current = true;
    return () => { alive.current = false; read.current?.abort(); };
  }, []);

  useEffect(() => {
    read.current?.abort();
    const controller = new AbortController();
    read.current = controller;
    const isCurrent = () => !controller.signal.aborted && current();
    if (refresh || retry) invalidateInFlightGets("/model-roles");
    void modelRoles(manager, { token, tokenOwner: owner, isAuthContextCurrent: isCurrent, signal: controller.signal })
      .then((result) => {
        if (!isCurrent()) return;
        setCatalog(result);
        onDispatchSupport(result?.effective_default_role !== undefined);
        setReadError("");
      })
      .catch((error: unknown) => { if (isCurrent()) setReadError(errorText(error)); });
    return () => controller.abort();
  }, [manager, refresh, retry, onDispatchSupport]);

  const open = (id: string, role?: ModelRole) => {
    if (!catalog || writing.current) return;
    setWriteError("");
    setEditor({
      id, role, revision: catalog.revision, handles: Object.keys(catalog.roles),
      configuredDefault: catalog.effective_default_role !== undefined ? catalog.default_role === id : undefined,
    });
  };
  const close = () => { if (!writing.current) setEditor(undefined); };
  const write = async (change: (context: { token: string; tokenOwner: string; isAuthContextCurrent: () => boolean }) => Promise<ModelRoles>) => {
    if (writing.current || !current()) return;
    writing.current = true;
    setBusy(true);
    setWriteError("");
    try {
      const result = await change({ token, tokenOwner: owner, isAuthContextCurrent: current });
      if (!current()) return;
      read.current?.abort();
      setCatalog((previous) => (previous && previous.revision > result.revision ? previous : result));
      onDispatchSupport(result.effective_default_role !== undefined);
      setReadError("");
      setEditor(undefined);
      toast(t("settings-collaborationroles.saved"), "ok");
      onChanged();
    } catch (error) {
      if (!current()) return;
      if (error instanceof ApiError && error.status === 409) {
        setWriteError(t("settings-collaborationroles.conflict"));
        setRetry((value) => value + 1);
      } else {
        setWriteError(errorText(error));
      }
    } finally {
      writing.current = false;
      if (current()) setBusy(false);
    }
  };

  if (catalog === null || (!catalog && !readError)) return null;
  const roles = Object.entries(catalog?.roles ?? {}).sort(([a, roleA], [b, roleB]) =>
    Number(Boolean(roleB.built_in)) - Number(Boolean(roleA.built_in)) || a.localeCompare(b));
  const customRoleLimitReached = roles.filter(([, role]) => !role.built_in).length >= MAX_MODEL_TIERS;

  return (
    <section data-testid="collaboration-roles-card" aria-label={t("settings-collaborationroles.title")} className="mb-4 rounded-card bg-surface px-3.5 py-3 shadow-card">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-label font-semibold text-ink">{t("settings-collaborationroles.title")}</h3>
        {catalog && <Button icon="plus" tone="quiet" size="sm" testId="add-collaboration-role" className="pointer-coarse:min-h-11" disabled={customRoleLimitReached} onClick={() => open("")}>{t("settings-collaborationroles.add")}</Button>}
      </div>
      {readError && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p role="alert" className="text-submeta text-red">{readError}</p>
          <Button tone="quiet" onClick={() => setRetry((value) => value + 1)}>{t("settings-modelconfiguration.retry")}</Button>
        </div>
      )}
      <div className="@container/roles divide-y divide-line">
        {roles.map(([id, role]) => {
          const resolved = role.effective_resolved;
          const primary = role.candidates?.[0] ?? role;
          const launcher = primary.launcher;
          const providerId = resolved?.provider || (launcher ? `launcher.${launcher}` : "");
          const providerTitle = resolvedProviderDisplay(resolved, providers);
          const known = providerById.get(providerId);
          const [provider] = roleLauncherSources(known ? [known] : [], providerId, providerTitle || undefined);
          const agent = provider ? modelProviderAgent(provider) : "";
          const visibleLabel = sourceLabels.get(agent)?.get(providerId);
          const source = provider
            ? visibleLabel ?? roleSourceLabels([...(sourceGroups.get(agent) ?? []), provider]).get(provider.id)
            : providerTitle;
          const model = resolvedModelDisplay(resolved) || primary.model || provider?.model;
          const displayModel = resolved?.model_name?.trim() || model;
          const speed = primary.speed && primary.speed !== "standard" ? t(`settings-modelprofiles.tier_speed_${primary.speed}`) : "";
          const agentLabel = agent && collaborationAgentName(agent);
          const setup = [agentLabel, source, displayModel].filter(Boolean).join(" · ");
          const pace = [effortTitle(resolved?.effort || primary.effort || ""), speed].filter(Boolean).join(" · ");
          const name = `@${role.display_name || id}`;
          const distinct = role.display_name && role.display_name !== id;
          const nameId = `${rowId}-${id}-name`;
          const descriptionId = `${rowId}-${id}-description`;
          const detailId = `${rowId}-${id}-detail`;
          return <div key={id} className="py-0.5 first:pt-0 last:pb-0">
            <button type="button" data-testid={`collaboration-role-${id}`} onClick={() => open(id, role)}
              aria-labelledby={nameId} aria-describedby={role.description ? `${descriptionId} ${detailId}` : detailId}
              className="flex min-h-11 w-full min-w-0 items-center gap-3 rounded-control px-2 py-1.5 text-left transition-colors hover:bg-hover focus-visible:outline-accent">
              <span className="grid min-w-0 flex-1 items-center gap-x-4 gap-y-1 @md/roles:grid-cols-2">
                <span className="min-w-0">
                  <span id={nameId} className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
                    <span className="max-w-full truncate text-card-title font-semibold text-accent-ink" title={name}>{name}</span>
                    {distinct && <span className="max-w-full truncate text-label text-ink-3">@{id}</span>}
                    {role.built_in && <Pill size="sm" wrap>{t("settings-collaborationroles.built_in")}</Pill>}
                    {catalog?.effective_default_role === id && <Pill size="sm">{t("settings-collaborationroles.default_badge")}</Pill>}
                  </span>
                  {role.description && <span id={descriptionId} className="line-clamp-2 break-words text-meta leading-snug text-ink-2 @md/roles:line-clamp-1" title={role.description}>{role.description}</span>}
                </span>
                <span id={detailId} className="min-w-0 text-label leading-snug text-ink-2 @md/roles:text-right">
                  {setup && <span className="block break-words" title={[agentLabel, source, model].filter(Boolean).join(" · ")}>{setup}</span>}
                  {pace && <span className="block truncate text-ink-3" title={pace}>{pace}</span>}
                  {!setup && !pace && <span className="text-ink-3">{t("settings-modelconfiguration.not_configured")}</span>}
                </span>
              </span>
              <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />
            </button>
          </div>;
        })}
      </div>
      {editor && (
        <Suspense fallback={<Dialog open onClose={close} title={t(editor.id ? "settings-collaborationroles.edit" : "settings-collaborationroles.add")}><Loading /></Dialog>}>
          <RoleEditor
            manager={manager} id={editor.id} role={editor.role} handles={editor.handles} providers={providers} busy={busy} error={writeError}
            configuredDefault={editor.configuredDefault}
            onClose={close}
            onSave={(id: string, fields: Omit<ModelRoleSaveInput, "revision">) => void write((context) => saveModelRole(id, { ...fields, revision: editor.revision }, manager, context))}
            onDelete={editor.id && !editor.role?.built_in ? () => void write((context) => deleteModelRole(editor.id, editor.revision, manager, context)) : undefined}
          />
        </Suspense>
      )}
    </section>
  );
}
