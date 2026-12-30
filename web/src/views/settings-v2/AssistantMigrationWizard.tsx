import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { hasKey, t } from "../../i18n";
import { ApiError, credentialOwner, errorText, isAbort, subscribeCredentialOwner, type api } from "../../lib/api";
import { uuid } from "../../lib/format";
import { Button, Dialog, Loading, Switch } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Row, settingsInputClass } from "../settings/SettingsParts";
import { plainErrorText } from "./plain-error-text";

const PATH = "/assistant/migration-batches";
const POLL_MS = 1000;
const TERMINAL_STATES = new Set(["completed", "partial", "failed", "undone", "undo_partial"]);
const ACTIVE_STATES = new Set(["executing", "undoing"]);
const UNSUPPORTED_STATUSES = new Set([404, 405, 501]);

interface MigrationMachine {
  id: string;
  name: string;
  online: boolean;
}

interface MigrationTarget {
  machine_id: string;
  online?: boolean;
  launcher_state?: string;
  mapping_state?: string;
  reason_code?: string;
}

interface MigrationItem {
  id: string;
  kind: string;
  title?: string;
  path?: string;
  status: string;
  reason_code?: string;
  selected?: boolean;
  required?: boolean;
  directory?: boolean;
  retryable?: boolean;
  attempts?: number;
  bytes?: number;
  batch_id?: string;
  error?: string;
}

function normalizePlan(plan: MigrationPlan): MigrationPlan {
  return {
    ...plan,
    conversations: plan.conversations ?? [],
    tasks: plan.tasks ?? [],
    files: plan.files ?? [],
    spaces: plan.spaces ?? [],
    blockers: plan.blockers ?? [],
    notices: plan.notices ?? [],
    counts: plan.counts ?? [],
  };
}

interface MigrationCount {
  kind: string;
  status: string;
  count: number;
}

interface MigrationPlan {
  plan_digest: string;
  source_machine_id: string;
  target: MigrationTarget;
  default_machine: MigrationItem;
  conversations: MigrationItem[];
  tasks: MigrationItem[];
  inbox_twin: MigrationItem;
  files: MigrationItem[];
  spaces: MigrationItem[];
  blockers: string[];
  notices: string[];
  counts: MigrationCount[];
  can_execute: boolean;
  include_files: boolean;
  include_other_conversations: boolean;
  move_inbox_twin: boolean;
  files_preserved_on_undo: boolean;
}

interface MigrationBatch {
  id: string;
  request_id: string;
  plan_digest: string;
  state: string;
  plan: MigrationPlan;
  steps: MigrationItem[];
  can_retry?: boolean;
  can_undo?: boolean;
  files_preserved?: boolean;
}

interface MigrationReply {
  plan?: MigrationPlan;
  batch?: MigrationBatch;
  duplicate?: boolean;
}

type BusyAction = "preview" | "confirm" | "retry" | "undo";

export interface AssistantMigrationWizardProps {
  manager: string;
  scopedApi: typeof api;
  machines: MigrationMachine[];
  sourceMachineId: string;
  onClose: () => void;
  onDefaultMachineChanged: () => void;
}

/** The manager and credential own one migration view. A changed scope gets a fresh request generation. */
export function AssistantMigrationWizard(props: AssistantMigrationWizardProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return <WizardBody key={JSON.stringify([props.manager, owner])} {...props} />;
}

function WizardBody({
  manager,
  scopedApi,
  machines,
  sourceMachineId,
  onClose,
  onDefaultMachineChanged,
}: AssistantMigrationWizardProps) {
  const candidates = machines.filter((machine) => machine.id && machine.id !== sourceMachineId);
  const [targetId, setTargetId] = useState(() =>
    candidates.find((machine) => machine.online)?.id ?? candidates[0]?.id ?? "");
  const [includeOtherConversations, setIncludeOtherConversations] = useState(false);
  const [includeFiles, setIncludeFiles] = useState(false);
  const [moveInboxTwin, setMoveInboxTwin] = useState(true);
  const [plan, setPlan] = useState<MigrationPlan | null>(null);
  const [batch, setBatch] = useState<MigrationBatch | null>(null);
  const [busy, setBusy] = useState<BusyAction | null>(null);
  const [error, setError] = useState("");
  const [errorDetail, setErrorDetail] = useState("");
  const [pollError, setPollError] = useState("");
  const [unsupported, setUnsupported] = useState(false);
  const [checkingRecent, setCheckingRecent] = useState(true);
  const requestId = useRef(uuid());
  const generation = useRef(0);
  const mounted = useRef(true);
  const actionAbort = useRef<AbortController | null>(null);
  const recentAbort = useRef<AbortController | null>(null);
  const pollAbort = useRef<AbortController | null>(null);
  const busyRef = useRef(false);
  const managerRef = useRef(manager);
  const onChangedRef = useRef(onDefaultMachineChanged);
  const defaultTouched = useRef(false);
  const terminalRefresh = useRef("");
  const targetHint = useId();
  const otherHint = useId();
  const filesHint = useId();
  const twinHint = useId();

  useLayoutEffect(() => {
    managerRef.current = manager;
    onChangedRef.current = onDefaultMachineChanged;
  });

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      generation.current += 1;
      actionAbort.current?.abort();
      recentAbort.current?.abort();
      pollAbort.current?.abort();
    };
  }, []);

  const current = (id: number, controller: AbortController) =>
    mounted.current && generation.current === id && managerRef.current === manager && !controller.signal.aborted;

  const begin = (action: BusyAction) => {
    if (busyRef.current) return false;
    busyRef.current = true;
    setBusy(action);
    setError("");
    setErrorDetail("");
    return true;
  };

  const fail = (failure: unknown, controller: AbortController, id: number) => {
    if (!current(id, controller) || isAbort(failure)) return;
    const status = httpStatus(failure);
  if (status !== undefined && UNSUPPORTED_STATUSES.has(status)) {
      setUnsupported(true);
      return;
    }
    setError(plainErrorText(failure));
    setErrorDetail(errorText(failure));
  };

  const finish = (controller: AbortController, id: number) => {
    if (actionAbort.current === controller) actionAbort.current = null;
    if (!current(id, controller)) return;
    busyRef.current = false;
    setBusy(null);
  };

  const preview = async () => {
    if (!targetId || !begin("preview")) return;
    const controller = new AbortController();
    actionAbort.current = controller;
    const id = generation.current;
    try {
      const reply = await scopedApi<MigrationReply>(PATH, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          preview: true,
          request_id: requestId.current,
          plan_digest: "",
          target_machine_id: targetId,
          include_files: includeFiles,
          include_other_conversations: includeOtherConversations,
          move_inbox_twin: moveInboxTwin,
        }),
        signal: controller.signal,
      });
      if (!current(id, controller)) return;
      if (!reply.plan) {
        setError(t("settings-assistantsettings.migration_invalid_reply"));
        return;
      }
      setPlan(normalizePlan(reply.plan));
      setUnsupported(false);
    } catch (failure) {
      fail(failure, controller, id);
    } finally {
      finish(controller, id);
    }
  };

  const confirm = async () => {
    if (!plan?.can_execute || !begin("confirm")) return;
    const controller = new AbortController();
    actionAbort.current = controller;
    const id = generation.current;
    const digest = plan.plan_digest;
    const conversationIds = plan.conversations.filter((item) => item.selected).map((item) => item.id);
    try {
      const reply = await scopedApi<MigrationReply>(PATH, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          preview: false,
          request_id: requestId.current,
          plan_digest: digest,
          target_machine_id: plan.target.machine_id,
          include_files: plan.include_files,
          include_other_conversations: plan.include_other_conversations,
          conversation_ids: conversationIds,
          move_inbox_twin: plan.move_inbox_twin,
        }),
        signal: controller.signal,
      });
      if (!current(id, controller)) return;
      if (!reply.batch) {
        setError(t("settings-assistantsettings.migration_invalid_reply"));
        return;
      }
      applyBatch(reply.batch);
      setPlan(null);
    } catch (failure) {
      fail(failure, controller, id);
    } finally {
      finish(controller, id);
    }
  };

  const action = async (name: "retry" | "undo") => {
    if (!batch || (name === "retry" ? !batch.can_retry : !batch.can_undo) || !begin(name)) return;
    const controller = new AbortController();
    actionAbort.current = controller;
    const id = generation.current;
    try {
      const reply = await scopedApi<MigrationReply>(`${PATH}/${encodeURIComponent(batch.id)}/${name}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ request_id: uuid() }),
        signal: controller.signal,
      });
      if (!current(id, controller)) return;
      if (!reply.batch) {
        setError(t("settings-assistantsettings.migration_invalid_reply"));
        return;
      }
      applyBatch(reply.batch);
      setPollError("");
    } catch (failure) {
      fail(failure, controller, id);
    } finally {
      finish(controller, id);
    }
  };

  const applyBatch = (next: MigrationBatch) => {
    const defaultStep = next.steps.find((item) => item.kind === "default_machine");
    if (defaultStep?.status === "succeeded" || defaultStep?.status === "undone") defaultTouched.current = true;
    setBatch(next);
    if (TERMINAL_STATES.has(next.state) && defaultTouched.current) {
      const refreshKey = `${next.id}:${next.state}`;
      if (terminalRefresh.current !== refreshKey) {
        terminalRefresh.current = refreshKey;
        onChangedRef.current();
      }
    }
  };

  const batchId = batch?.id;
  const batchState = batch?.state;

  // Reopen the latest durable result after closing, a reload, or a manager restart. The server orders newest first.
  useEffect(() => {
    const controller = new AbortController();
    recentAbort.current = controller;
    const id = generation.current;
    scopedApi<{ batches?: MigrationBatch[] }>(PATH, { signal: controller.signal }).then(
      (reply) => {
        if (!current(id, controller)) return;
        const latest = reply.batches?.[0];
        if (latest) applyBatch(latest);
      },
      (failure) => {
        if (!current(id, controller) || isAbort(failure)) return;
        const status = httpStatus(failure);
        if (status !== undefined && UNSUPPORTED_STATUSES.has(status)) {
          setUnsupported(true);
        } else {
          setError(plainErrorText(failure));
          setErrorDetail(errorText(failure));
        }
      },
    ).finally(() => {
      if (recentAbort.current === controller) recentAbort.current = null;
      if (current(id, controller)) setCheckingRecent(false);
    });
    return () => controller.abort();
  }, [scopedApi]);

  useEffect(() => {
    if (!batchId || !batchState || !ACTIVE_STATES.has(batchState)) return;
    let disposed = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let controller: AbortController | null = null;
    const id = generation.current;

    const poll = async () => {
      if (disposed) return;
      controller = new AbortController();
      pollAbort.current = controller;
      try {
        const reply = await scopedApi<MigrationReply>(`${PATH}/${encodeURIComponent(batchId)}`, {
          signal: controller.signal,
        });
        if (disposed || !current(id, controller) || !reply.batch) return;
        applyBatch(reply.batch);
        setPollError("");
        if (ACTIVE_STATES.has(reply.batch.state)) timer = setTimeout(() => void poll(), POLL_MS);
      } catch (failure) {
        if (disposed || !current(id, controller) || isAbort(failure)) return;
        setPollError(t("settings-assistantsettings.migration_poll_error"));
        setErrorDetail(errorText(failure));
        timer = setTimeout(() => void poll(), POLL_MS);
      } finally {
        if (pollAbort.current === controller) pollAbort.current = null;
      }
    };
    timer = setTimeout(() => void poll(), POLL_MS);
    return () => {
      disposed = true;
      if (timer) clearTimeout(timer);
      controller?.abort();
      if (pollAbort.current === controller) pollAbort.current = null;
    };
  }, [batchId, batchState, scopedApi]);

  const regenerate = () => {
    requestId.current = uuid();
    setPlan(null);
    setError("");
    setErrorDetail("");
  };

  const startAnother = () => {
    requestId.current = uuid();
    defaultTouched.current = false;
    terminalRefresh.current = "";
    setBatch(null);
    setPlan(null);
    setPollError("");
    setError("");
    setErrorDetail("");
    setTargetId(candidates.find((machine) => machine.online)?.id ?? candidates[0]?.id ?? "");
  };

  const changeTarget = (next: string) => {
    setTargetId(next);
    regenerate();
  };

  const machineName = (id: string) => machines.find((machine) => machine.id === id)?.name
    || t("settings-assistantsettings.migration_unknown_computer");
  const title = unsupported
    ? t("settings-assistantsettings.migration_title_setup")
    : batch
      ? batch.state === "undoing" || batch.state === "undone"
        ? t("settings-assistantsettings.migration_title_undo")
        : t("settings-assistantsettings.migration_title_result")
      : plan
        ? t("settings-assistantsettings.migration_title_preview")
        : t("settings-assistantsettings.migration_title_setup");

  const footer = (
    <div className="flex flex-wrap justify-end gap-2">
      {!batch && !unsupported && !checkingRecent && (
        <Button className="touch-hit" tone="quiet" disabled={busy !== null} onClick={onClose}>{t("common.cancel")}</Button>
      )}
      {!batch && !plan && !unsupported && !checkingRecent && (
        <Button className="touch-hit"
          tone="primary"
          busy={busy === "preview"}
          disabled={!targetId || busy !== null || candidates.length === 0}
          testId="migration-preview"
          onClick={() => void preview()}
        >
          {t("settings-assistantsettings.migration_review")}
        </Button>
      )}
      {plan && !batch && !unsupported && !checkingRecent && (
        <>
          <Button className="touch-hit" tone="quiet" disabled={busy !== null} testId="migration-change-choices" onClick={regenerate}>
            {t("settings-assistantsettings.migration_change_choices")}
          </Button>
          <Button className="touch-hit" busy={busy === "preview"} disabled={busy !== null} testId="migration-check-again" onClick={() => void preview()}>
            {t("settings-assistantsettings.migration_check_again")}
          </Button>
          <Button className="touch-hit"
            tone="primary"
            busy={busy === "confirm"}
            disabled={!plan.can_execute || busy !== null}
            testId="migration-confirm"
            onClick={() => void confirm()}
          >
            {t("settings-assistantsettings.migration_confirm_action")}
          </Button>
        </>
      )}
      {batch?.can_retry && (
        <Button className="touch-hit" busy={busy === "retry"} disabled={busy !== null} testId="migration-retry" onClick={() => void action("retry")}>
          {t("settings-assistantsettings.migration_retry_failures")}
        </Button>
      )}
      {batch?.can_undo && (
        <Button className="touch-hit" busy={busy === "undo"} disabled={busy !== null} testId="migration-undo" onClick={() => void action("undo")}>
          {t("settings-assistantsettings.migration_undo")}
        </Button>
      )}
      {batch && !ACTIVE_STATES.has(batch.state) && (
        <Button className="touch-hit" tone="quiet" disabled={busy !== null} testId="migration-new" onClick={startAnother}>
          {t("settings-assistantsettings.migration_new")}
        </Button>
      )}
      {batch && <Button className="touch-hit" tone="primary" onClick={onClose}>{t("common.close")}</Button>}
      {(unsupported || checkingRecent) && <Button className="touch-hit" tone="primary" onClick={onClose}>{t("common.close")}</Button>}
    </div>
  );

  return (
    <Dialog open onClose={onClose} title={title} footer={footer}>
      <div className="flex min-w-0 flex-col gap-3">
        {checkingRecent ? (
          <Loading label={t("settings-assistantsettings.migration_checking_recent")} />
        ) : unsupported ? (
          <p role="status" className="text-meta leading-relaxed text-ink-2">
            {t("settings-assistantsettings.migration_unsupported")}
          </p>
        ) : batch ? (
          <BatchView batch={batch} pollError={pollError} />
        ) : plan ? (
          <PlanView plan={plan} targetName={machineName(targetId)} />
        ) : (
          <div className="flex flex-col gap-3">
            <p className="text-meta leading-relaxed text-ink-2">
              {t("settings-assistantsettings.migration_intro")}
            </p>
            <div>
              <label htmlFor={targetHint} className="mb-1 block text-meta font-medium text-ink">
                {t("settings-assistantsettings.migration_target")}
              </label>
              <select
                id={targetHint}
                data-testid="migration-target"
                className={`${settingsInputClass} pointer-coarse:min-h-11`}
                value={targetId}
                disabled={busy !== null || candidates.length === 0}
                onChange={(event) => changeTarget(event.target.value)}              >
                {candidates.length === 0 && (
                  <option value="">{t("settings-assistantsettings.migration_target_placeholder")}</option>
                )}
                {candidates.map((machine) => (
                  <option key={machine.id} value={machine.id}>
                    {machineName(machine.id)} · {t(machine.online
                      ? "settings-assistantsettings.online"
                      : "settings-assistantsettings.offline")}
                  </option>
                ))}
              </select>
              {candidates.length === 0 && (
                <p className="mt-1 text-label leading-relaxed text-ink-3">
                  {t("settings-assistantsettings.migration_no_target")}
                </p>
              )}
            </div>
            <div className="divide-y divide-line rounded-card bg-inset shadow-hairline">
              <Row
                wrapLabel
                wrapHint
                label={t("settings-assistantsettings.migration_other_conversations")}
                hint={t("settings-assistantsettings.migration_other_conversations_hint")}
                hintId={otherHint}
              >
                <Switch
                  on={includeOtherConversations}
                  disabled={busy !== null}
                  label={t("settings-assistantsettings.migration_other_conversations")}
                  describedBy={otherHint}
                  testId="migration-include-other"
                  onChange={(on) => {
                    setIncludeOtherConversations(on);
                    regenerate();
                  }}
                />
              </Row>
              <Row
                wrapLabel
                wrapHint
                label={t("settings-assistantsettings.migration_files")}
                hint={t("settings-assistantsettings.migration_files_hint")}
                hintId={filesHint}
              >
                <Switch
                  on={includeFiles}
                  disabled={busy !== null}
                  label={t("settings-assistantsettings.migration_files")}
                  describedBy={filesHint}
                  testId="migration-include-files"
                  onChange={(on) => {
                    setIncludeFiles(on);
                    regenerate();
                  }}
                />
              </Row>
              <Row
                wrapLabel
                wrapHint
                label={t("settings-assistantsettings.migration_twin")}
                hint={t("settings-assistantsettings.migration_twin_hint")}
                hintId={twinHint}
              >
                <Switch
                  on={moveInboxTwin}
                  disabled={busy !== null}
                  label={t("settings-assistantsettings.migration_twin")}
                  describedBy={twinHint}
                  testId="migration-move-twin"
                  onChange={(on) => {
                    setMoveInboxTwin(on);
                    regenerate();
                  }}
                />
              </Row>
            </div>
          </div>
        )}

        {error && (
          <div role="alert" className="flex flex-col gap-1">
            <p className="break-words text-meta text-red">{error}</p>
          </div>
        )}
        {errorDetail && <TechnicalDetails detail={errorDetail} />}
        {batch && (
          <TechnicalDetails
            detail={[
              `${t("settings-assistantsettings.migration_batch_id")}: ${batch.id}`,
              `${t("settings-assistantsettings.migration_request_id")}: ${batch.request_id || requestId.current}`,
              `${t("settings-assistantsettings.migration_plan_digest")}: ${batch.plan_digest}`,
            ].join("\n")}
          />
        )}
      </div>
    </Dialog>
  );
}

function PlanView({ plan, targetName }: { plan: MigrationPlan; targetName: string }) {
  const items = [
    ...plan.conversations,
    ...plan.tasks,
    plan.inbox_twin,
    ...plan.files,
    ...plan.spaces,
  ].filter(Boolean);
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p className="break-words text-meta leading-relaxed text-ink-2">
        {t("settings-assistantsettings.migration_target_summary", {
          machine: targetName,
        })}
      </p>
      <p className="text-meta leading-relaxed text-ink-2">
        {t("settings-assistantsettings.migration_confirm_intro")}
      </p>

      <section aria-label={t("settings-assistantsettings.migration_summary_title")}>
        <h3 className="mb-1 text-meta font-semibold text-ink">
          {t("settings-assistantsettings.migration_summary_title")}
        </h3>
        <p className="mb-2 text-label leading-relaxed text-ink-3">
          {t("settings-assistantsettings.migration_summary_hint")}
        </p>
        <ul className="flex flex-col gap-1">
          {plan.counts.map((count) => (
            <li key={`${count.kind}-${count.status}`} className="flex flex-wrap items-baseline justify-between gap-2 text-meta">
              <span className="text-ink-2">{kindLabel(count.kind)}</span>
              <span className="text-ink-3">
                {statusLabel(count.status)} · {count.count}
              </span>
            </li>
          ))}
        </ul>
      </section>

      {plan.blockers.length > 0 && (
        <section aria-label={t("settings-assistantsettings.migration_blockers_title")}>
          <h3 className="mb-1 text-meta font-semibold text-orange">
            {t("settings-assistantsettings.migration_blockers_title")}
          </h3>
          <ul className="flex list-disc flex-col gap-1 pl-5 text-meta text-orange">
            {plan.blockers.map((reason) => <li key={reason}>{reasonText(reason)}</li>)}
          </ul>
        </section>
      )}

      {plan.notices.length > 0 && (
        <section aria-label={t("settings-assistantsettings.migration_notices_title")}>
          <h3 className="mb-1 text-meta font-semibold text-ink">
            {t("settings-assistantsettings.migration_notices_title")}
          </h3>
          <ul className="flex list-disc flex-col gap-1 pl-5 text-meta text-ink-2">
            {plan.notices.map((notice) => <li key={notice}>{reasonText(notice)}</li>)}
          </ul>
        </section>
      )}

      <section className="rounded-card bg-inset p-3 shadow-hairline">
        <h3 className="text-meta font-semibold text-ink">
          {t("settings-assistantsettings.migration_spaces_title")}
        </h3>
        <p className="mt-1 text-label leading-relaxed text-ink-3">
          {t("settings-assistantsettings.migration_spaces_body")}
        </p>
        {plan.spaces.length > 0 && (
          <ul className="mt-2 flex flex-col gap-1">
            {plan.spaces.map((space) => (
              <li key={space.id} className="break-words text-label text-ink-2">
                {itemTitle(space)} · {statusLabel(space.status)}
              </li>
            ))}
          </ul>
        )}
      </section>

      <DisclosureSection
        className="text-meta"
        headerClassName="inline-flex items-center gap-1 cursor-pointer touch-hit py-1 text-ink-2"
        header={t("settings-assistantsettings.migration_items_disclosure")}
      >
        <ul className="mt-2 flex flex-col gap-2">
          {items.map((item) => (
            <li key={`${item.kind}-${item.id}`} className="min-w-0 break-words">
              <div className="text-meta text-ink">{itemTitle(item)}</div>
              <div className="text-label text-ink-3">
                {kindLabel(item.kind)} · {statusLabel(item.status)}
                {item.reason_code ? ` · ${reasonText(item.reason_code)}` : ""}
              </div>
            </li>
          ))}
        </ul>
      </DisclosureSection>

      <p className="text-label leading-relaxed text-ink-3">
        {t("settings-assistantsettings.migration_confirm_scope")}
      </p>
      {plan.blockers.length > 0 && (
        <p role="status" className="text-label leading-relaxed text-orange">
          {t("settings-assistantsettings.migration_blocked_confirm_hint")}
        </p>
      )}
      <DisclosureSection
        className="text-label text-ink-3"
        headerClassName="inline-flex items-center gap-1 cursor-pointer touch-hit py-1"
        header={t("settings-assistantsettings.migration_technical_details")}
      >
        <pre className="mt-1 whitespace-pre-wrap break-words font-mono">
          {[
            `${t("settings-assistantsettings.migration_plan_digest")}: ${plan.plan_digest}`,
            `${t("settings-assistantsettings.migration_target")}: ${plan.target.machine_id}`,
            ...plan.blockers,
            ...plan.notices,
          ].join("\n")}
        </pre>
      </DisclosureSection>
    </div>
  );
}

function BatchView({ batch, pollError }: { batch: MigrationBatch; pollError: string }) {
  const active = ACTIVE_STATES.has(batch.state);
  const showFilesNote = Boolean(batch.plan?.include_files && (batch.files_preserved || batch.plan.files_preserved_on_undo));
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p role="status" aria-live="polite" className="text-meta font-medium text-ink">
        {stateLabel(batch.state)}
      </p>
      {active && (
        <p className="text-label leading-relaxed text-ink-3">
          {t("settings-assistantsettings.migration_progress_hint")}
        </p>
      )}
      {pollError && <p role="alert" className="text-meta text-red">{pollError}</p>}
      {showFilesNote && TERMINAL_STATES.has(batch.state) && (
        <p className="text-label leading-relaxed text-ink-3">
          {t("settings-assistantsettings.migration_result_files")}
        </p>
      )}
      <ul className="flex flex-col gap-2">
        {batch.steps.map((step) => (
          <li key={`${step.kind}-${step.id}`} className="min-w-0 rounded-card bg-inset p-3 shadow-hairline">
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <span className="min-w-0 break-words text-meta text-ink">{itemTitle(step)}</span>
              <span className="text-label text-ink-3">{statusLabel(step.status)}</span>
            </div>
            {step.reason_code && (
              <p className="mt-1 break-words text-label leading-relaxed text-ink-3">
                {reasonText(step.reason_code)}
              </p>
            )}
            {step.error && (
              <DisclosureSection
                className="mt-1 text-label text-ink-3"
                headerClassName="inline-flex items-center gap-1 cursor-pointer touch-hit py-1"
                header={t("settings-assistantsettings.migration_step_error_details")}
              >
                <pre className="whitespace-pre-wrap break-words font-mono">{step.error}</pre>
              </DisclosureSection>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

function TechnicalDetails({ detail }: { detail: string }) {
  return (
    <DisclosureSection
      className="text-label text-ink-3"
      headerClassName="inline-flex items-center gap-1 cursor-pointer touch-hit py-1"
      header={t("settings-assistantsettings.migration_technical_details")}
    >
      <pre className="mt-1 whitespace-pre-wrap break-words font-mono">{detail}</pre>
    </DisclosureSection>
  );
}

function itemTitle(item: MigrationItem): string {
  return item.title || kindLabel(item.kind);
}

function localizedCode(prefix: string, code: string, fallback: string): string {
  const key = `settings-assistantsettings.${prefix}${code}`;
  return hasKey(key) ? t(key) : t(fallback);
}

function kindLabel(kind: string): string {
  return localizedCode("migration_kind_", kind, "settings-assistantsettings.migration_kind_other");
}

function statusLabel(status: string): string {
  return localizedCode("migration_status_", status, "settings-assistantsettings.migration_status_unknown");
}

function stateLabel(state: string): string {
  return localizedCode("migration_state_", state, "settings-assistantsettings.migration_state_unknown");
}

function reasonText(reason: string): string {
  return localizedCode("migration_reason_", reason, "settings-assistantsettings.migration_reason_unknown");
}

function httpStatus(failure: unknown): number | undefined {
  if (failure instanceof ApiError) return failure.status;
  if (typeof failure === "object" && failure && "status" in failure && typeof failure.status === "number") {
    return failure.status;
  }
  return undefined;
}
