// Named assistant behavior section inside the Background & Timeline workbench scene (#37328 Slice 3).
// Strictly reads and writes the selected assistant's `/assistant` profile (delivery destination & turn rhythm),
// completely isolated from the layout scope and public ui_placements resource above.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../../lib/api";
import { MANAGER_HEADER } from "../../../lib/manager-choice";
import { refreshAssistant, useStore } from "../../../lib/store";
import { Loading, Switch, cx, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { settingsFieldClass } from "../../settings/SettingsParts";
import type { WorkbenchManagementLink } from "../interface-layout-catalog";

interface AssistantTimelineBehaviorProfile {
  manager?: string;
  main_tasks_quiet?: boolean;
  main_background_to_notifications?: boolean;
  interject_background?: boolean;
}

const AUTOMATION_FLOW_LINK: WorkbenchManagementLink = {
  labelKey: "settings-ui-layout.tl_behavior_open_automation",
  route: { category: "automation", anchor: "conversation-flow" },
  assistantScoped: true,
};

export interface TimelineAssistantBehaviorSectionProps {
  managerId: string;
  assistantName: string;
  onJumpToAutomation?: (link: WorkbenchManagementLink, sourceLabel: string) => void;
}

export function TimelineAssistantBehaviorSection({
  managerId,
  assistantName,
  onJumpToAutomation,
}: TimelineAssistantBehaviorSectionProps) {
  const readOnlySession = useStore((s) => s.readOnlySession);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([owner, managerId]);

  const [profileState, setProfileState] = useState<{ scope: string; profile: AssistantTimelineBehaviorProfile | null }>({
    scope: "",
    profile: null,
  });
  const [loadState, setLoadState] = useState<{ scope: string; loading: boolean; error: string }>({
    scope: "",
    loading: true,
    error: "",
  });
  const [busyState, setBusyState] = useState<{ scope: string; field: string | null }>({
    scope: "",
    field: null,
  });

  const profile = profileState.scope === scopeKey ? profileState.profile : null;
  const loading = loadState.scope === scopeKey ? loadState.loading : true;
  const error = loadState.scope === scopeKey ? loadState.error : "";
  const busyField = busyState.scope === scopeKey ? busyState.field : null;

  const mountedRef = useRef(true);
  const scopeKeyRef = useRef(scopeKey);
  scopeKeyRef.current = scopeKey;
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const readSeqRef = useRef(0);
  const writeSeqRef = useRef(0);
  const busyRef = useRef(false);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: {
          ...Object.fromEntries(new Headers(init?.headers)),
          ...(managerId ? { [MANAGER_HEADER]: managerId } : {}),
        },
      }),
    [managerId],
  );

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
      readSeqRef.current += 1;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      writeSeqRef.current += 1;
      busyRef.current = false;
      setBusyState({ scope: scopeKey, field: null });
    }
  }, [scopeKey]);

  useEffect(() => {
    const controller = new AbortController();
    const requestOwner = owner;
    const requestScope = scopeKey;
    const requestEpoch = scopeEpochRef.current;
    const readSeq = ++readSeqRef.current;
    const isCurrentRead = () =>
      !controller.signal.aborted &&
      mountedRef.current &&
      scopeKeyRef.current === requestScope &&
      scopeEpochRef.current === requestEpoch &&
      readSeqRef.current === readSeq &&
      credentialOwner() === requestOwner;

    setLoadState({ scope: requestScope, loading: true, error: "" });
    setProfileState({ scope: requestScope, profile: null });
    scopedApi<AssistantTimelineBehaviorProfile>("/assistant", { signal: controller.signal }).then(
      (res) => {
        if (!isCurrentRead()) return;
        setProfileState({ scope: requestScope, profile: res });
        setLoadState({ scope: requestScope, loading: false, error: "" });
      },
      (err) => {
        if (!isCurrentRead()) return;
        setLoadState({ scope: requestScope, loading: false, error: errorText(err) });
      },
    );
    return () => {
      controller.abort();
      readSeqRef.current += 1;
    };
  }, [owner, scopeKey, scopedApi]);

  const patchProfile = useCallback(
    async <K extends keyof AssistantTimelineBehaviorProfile>(
      field: K,
      value: AssistantTimelineBehaviorProfile[K],
      opts?: { confirm?: boolean; refresh?: boolean; unconfirmedKey?: string },
    ) => {
      if (readOnlySession || busyRef.current || busyField || !profile) return;
      const before = profile;
      const requestOwner = owner;
      const requestManagerId = managerId;
      const requestScope = scopeKey;
      const requestEpoch = scopeEpochRef.current;
      const requestSeq = ++writeSeqRef.current;
      const isSameScope = () =>
        scopeKeyRef.current === requestScope &&
        scopeEpochRef.current === requestEpoch &&
        credentialOwner() === requestOwner;
      const isCurrentWrite = () =>
        mountedRef.current && isSameScope() && writeSeqRef.current === requestSeq;

      busyRef.current = true;
      setBusyState({ scope: requestScope, field });
      if (!opts?.confirm) {
        setProfileState((cur) =>
          cur.scope === requestScope && cur.profile
            ? { scope: requestScope, profile: { ...cur.profile, [field]: value } }
            : cur,
        );
      }
      try {
        const res = await scopedApi<AssistantTimelineBehaviorProfile>("/assistant", {
          method: "PUT",
          json: { [field]: value },
        });
        if (!isSameScope()) return;
        if (opts?.confirm) {
          if ((requestManagerId && res.manager && res.manager !== requestManagerId) || res[field] !== value) {
            throw new Error(t(opts.unconfirmedKey ?? "settings-ui-layout.tl_behavior_save_failed"));
          }
        }
        if (opts?.refresh) {
          void Promise.resolve(refreshAssistant()).catch(() => {});
        }
        if (!isCurrentWrite()) return;
        setProfileState((cur) =>
          cur.scope === requestScope && cur.profile
            ? { scope: requestScope, profile: { ...cur.profile, ...res } }
            : { scope: requestScope, profile: res },
        );
      } catch (err) {
        if (!isCurrentWrite()) return;
        setProfileState({ scope: requestScope, profile: before });
        toast(t("settings-ui-layout.tl_behavior_save_failed_detail", { error: errorText(err) }), "error");
      } finally {
        if (writeSeqRef.current === requestSeq) {
          busyRef.current = false;
          if (isCurrentWrite()) setBusyState({ scope: requestScope, field: null });
        }
      }
    },
    [busyField, managerId, owner, profile, readOnlySession, scopeKey, scopedApi],
  );

  const hasDeliveryToggle = typeof profile?.main_background_to_notifications === "boolean";
  const hasQuietToggle = typeof profile?.main_tasks_quiet === "boolean";
  const hasFollowUpMode = typeof profile?.interject_background === "boolean";

  return (
    <section
      className="uil-tl-card uil-tl-behavior-card"
      data-testid="uil-timeline-behavior-section"
      data-assistant-manager={managerId}
      aria-label={t("settings-ui-layout.tl_behavior_title", { assistant: assistantName })}
    >
      <div className="uil-tl-card-head">
        <div className="uil-tl-card-title-group">
          <Icon name="spark" size={14} stroke={1.9} className="shrink-0 text-accent-ink" />
          <div className="min-w-0">
            <h3 className="uil-tl-card-title">
              {t("settings-ui-layout.tl_behavior_title", { assistant: assistantName })}
            </h3>
            <p className="uil-tl-card-desc">{t("settings-ui-layout.tl_behavior_desc")}</p>
          </div>
        </div>
        <span className="uil-tl-isolation-pill" data-testid="uil-timeline-behavior-isolation-badge">
          <Icon name="lock" size={10} />
          <span>{t("settings-ui-layout.tl_behavior_scope_badge")}</span>
        </span>
      </div>

      <div className="uil-tl-card-body">
        {loading ? (
          <div className="uil-tl-behavior-state">
            <Loading />
          </div>
        ) : error ? (
          <div className="uil-tl-behavior-state uil-tl-behavior-error" role="status">
            <Icon name="info" size={13} className="shrink-0" />
            <span>{t("settings-ui-layout.tl_behavior_unavailable", { assistant: assistantName })}</span>
          </div>
        ) : (
          <div className="uil-tl-behavior-rows">
            {hasDeliveryToggle && (
              <div className="uil-tl-behavior-row" data-testid="uil-tl-behavior-delivery-row">
                <div className="uil-tl-behavior-copy">
                  <span className="uil-tl-row-label">
                    {t("settings-ui-layout.tl_behavior_delivery_label")}
                  </span>
                  <span className="uil-tl-row-desc">
                    {t("settings-ui-layout.tl_behavior_delivery_desc")}
                  </span>
                </div>
                <Switch
                  on={Boolean(profile?.main_background_to_notifications)}
                  disabled={readOnlySession || Boolean(busyField)}
                  label={t("settings-ui-layout.tl_behavior_delivery_label")}
                  onChange={(on) =>
                    void patchProfile("main_background_to_notifications", on, {
                      confirm: true,
                      refresh: true,
                      unconfirmedKey: "settings-ui-layout.tl_behavior_save_failed",
                    })
                  }
                />
              </div>
            )}

            {hasQuietToggle && (
              <div className="uil-tl-behavior-row" data-testid="uil-tl-behavior-quiet-row">
                <div className="uil-tl-behavior-copy">
                  <span className="uil-tl-row-label">
                    {t("settings-ui-layout.tl_behavior_quiet_label")}
                  </span>
                  <span className="uil-tl-row-desc">
                    {t("settings-ui-layout.tl_behavior_quiet_desc")}
                  </span>
                </div>
                <Switch
                  on={Boolean(profile?.main_tasks_quiet)}
                  disabled={readOnlySession || Boolean(busyField)}
                  label={t("settings-ui-layout.tl_behavior_quiet_label")}
                  onChange={(on) => void patchProfile("main_tasks_quiet", on)}
                />
              </div>
            )}

            {hasFollowUpMode && (
              <div className="uil-tl-behavior-row uil-tl-behavior-row-select" data-testid="uil-tl-behavior-rhythm-row">
                <div className="uil-tl-behavior-copy">
                  <label htmlFor="uil-tl-rhythm-select" className="uil-tl-row-label">
                    {t("settings-ui-layout.tl_behavior_rhythm_label")}
                  </label>
                  <span className="uil-tl-row-desc">
                    {t("settings-ui-layout.tl_behavior_rhythm_desc")}
                  </span>
                </div>
                <select
                  id="uil-tl-rhythm-select"
                  data-testid="uil-tl-rhythm-select"
                  aria-label={t("settings-ui-layout.tl_behavior_rhythm_label")}
                  value={profile?.interject_background ? "immediate" : "queue"}
                  disabled={readOnlySession || Boolean(busyField)}
                  className={cx(settingsFieldClass, "uil-tl-behavior-select")}
                  onChange={(e) => {
                    const nextVal = e.target.value === "immediate";
                    if (nextVal !== profile?.interject_background) {
                      void patchProfile("interject_background", nextVal, {
                        confirm: true,
                        refresh: true,
                        unconfirmedKey: "settings-ui-layout.tl_behavior_save_failed",
                      });
                    }
                  }}
                >
                  <option value="queue">{t("settings-ui-layout.tl_behavior_rhythm_queue")}</option>
                  <option value="immediate">{t("settings-ui-layout.tl_behavior_rhythm_immediate")}</option>
                </select>
              </div>
            )}

            {!hasDeliveryToggle && !hasQuietToggle && !hasFollowUpMode && (
              <div className="uil-tl-behavior-state">
                <span>{t("settings-ui-layout.tl_behavior_empty")}</span>
              </div>
            )}
          </div>
        )}

        {onJumpToAutomation && (
          <div className="uil-tl-behavior-foot">
            <button
              type="button"
              className="uil-setting-link"
              data-testid="uil-tl-open-automation"
              onClick={() =>
                onJumpToAutomation(
                  AUTOMATION_FLOW_LINK,
                  t("settings-ui-layout.scene_timeline"),
                )
              }
            >
              <span>{t("settings-ui-layout.tl_behavior_open_automation")}</span>
              <Icon name="arrowUpRight" size={11} stroke={2} />
            </button>
          </div>
        )}
      </div>
    </section>
  );
}
