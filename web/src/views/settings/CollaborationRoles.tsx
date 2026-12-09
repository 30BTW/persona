import { Suspense, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, getToken, invalidateInFlightGets, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import { providerName, type ModelProvider } from "../../lib/model-config";
import { resolvedModelDisplay, resolvedProviderDisplay } from "../../lib/model-config-execution";
import { deleteModelRole, MAX_MODEL_TIERS, modelRoles, saveModelRole, type ModelRole, type ModelRoles, type ModelRoleSaveInput } from "../../lib/model-profiles";
import { effortTitle } from "../../lib/session-actions";
import { Button, Dialog, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const RoleEditor = lazyPage(() => import("./CollaborationRoleEditor").then((module) => module.CollaborationRoleEditor));

type EditorSession = { id: string; role?: ModelRole; revision: number; handles: string[] };
type Props = { manager: string; providers: ModelProvider[]; refresh: number; onChanged: () => void };

export function CollaborationRoles(props: Props) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return <RolesForOwner key={owner} owner={owner} {...props} />;
}

function RolesForOwner({ manager, owner, providers, refresh, onChanged }: Props & { owner: string }) {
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
        setReadError("");
      })
      .catch((error: unknown) => { if (isCurrent()) setReadError(errorText(error)); });
    return () => controller.abort();
  }, [manager, refresh, retry]);

  const open = (id: string, role?: ModelRole) => {
    if (!catalog || writing.current) return;
    setWriteError("");
    setEditor({ id, role, revision: catalog.revision, handles: Object.keys(catalog.roles) });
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
          const launcher = resolvedProviderDisplay(resolved, providers) || (role.launcher && (providerName(`launcher.${role.launcher}`, providers) ?? role.launcher));
          const model = resolvedModelDisplay(resolved) || role.model;
          const displayModel = resolved?.model_name?.trim() || model;
          const speed = role.speed && role.speed !== "standard" ? t(`settings-modelprofiles.tier_speed_${role.speed}`) : "";
          const setup = [launcher, displayModel].filter(Boolean).join(" · ");
          const pace = [effortTitle(resolved?.effort || role.effort || ""), speed].filter(Boolean).join(" · ");
          const name = `@${role.display_name || id}`;
          const distinct = role.display_name && role.display_name !== id;
          const nameId = `${rowId}-${id}-name`;
          const descriptionId = `${rowId}-${id}-description`;
          const detailId = `${rowId}-${id}-detail`;
          return <div key={id} className="py-0.5 first:pt-0 last:pb-0">
            <button type="button" data-testid={`collaboration-role-${id}`} onClick={() => open(id, role)}
              aria-labelledby={nameId} aria-describedby={role.description ? `${descriptionId} ${detailId}` : detailId}
              className="flex min-h-11 w-full min-w-0 items-center gap-3 rounded-control px-2 py-1.5 text-left transition-colors hover:bg-hover focus-visible:outline-accent">
              <span className="grid min-w-0 flex-1 items-center gap-x-4 gap-y-1 @md/roles:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
                <span className="min-w-0">
                  <span id={nameId} className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
                    <span className="max-w-full truncate text-card-title font-semibold text-accent-ink" title={name}>{name}</span>
                    {distinct && <span className="max-w-full truncate text-label text-ink-3">@{id}</span>}
                    {role.built_in && <span className="max-w-full rounded-control bg-inset px-1.5 text-submeta text-ink-2">{t("settings-collaborationroles.built_in")}</span>}
                  </span>
                  {role.description && <span id={descriptionId} className="line-clamp-2 break-words text-meta leading-snug text-ink-2 @md/roles:line-clamp-1" title={role.description}>{role.description}</span>}
                </span>
                <span id={detailId} className="min-w-0 text-label leading-snug text-ink-2 @md/roles:text-right">
                  {setup && <span className="block truncate" title={[launcher, model].filter(Boolean).join(" · ")}>{setup}</span>}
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
            onClose={close}
            onSave={(id: string, fields: Omit<ModelRoleSaveInput, "revision">) => void write((context) => saveModelRole(id, { ...fields, revision: editor.revision }, manager, context))}
            onDelete={editor.id && !editor.role?.built_in ? () => void write((context) => deleteModelRole(editor.id, editor.revision, manager, context)) : undefined}
          />
        </Suspense>
      )}
    </section>
  );
}
