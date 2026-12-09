// Shared Hub group collaboration & Feishu roundtable template controls (#18605, #24839).
// Used by both Settings v2 (`NotificationsMessagesCard`) and legacy `MessagesSettings`.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import {
  collabLarkSetting,
  collabSetting,
  listCollabGroups,
  setCollabEnabled,
  setCollabLark,
  type CollabGroup,
  type CollabLarkSetting,
} from "../../lib/collab";
import { messagingSourcesStore } from "../../lib/messaging-sources";
import { useStore } from "../../lib/store";
import { cx, toast } from "../../ui/atoms";
import { Group, Row, SettingMetaBadge, settingsFieldClass, Switch } from "./SettingsParts";

type CollabState =
  | { status: "loading" }
  | { status: "unavailable" }
  | { status: "ready"; enabled: boolean; writable: boolean; busy: boolean };

/**
 * Hub-wide group collaboration toggle plus Feishu roundtable template group controls.
 * - `grouped`: wraps rows in a standalone `<Group>` (legacy `MessagesSettings`).
 * - `hideWhenUnavailable`: hides the rows cleanly when the Hub lacks `/settings/collab` (404)
 *   or denies access (403) so Settings v2 never leaves a dead switch.
 */
export function CollabSettingsRows({
  grouped = false,
  hideWhenUnavailable = false,
}: {
  grouped?: boolean;
  hideWhenUnavailable?: boolean;
}) {
  const readOnlySession = useStore((s) => s.readOnlySession);
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const credentialRef = useRef(credential);
  credentialRef.current = credential;
  const [state, setState] = useState<CollabState>({ status: "loading" });

  useEffect(() => {
    const gen = credential;
    let live = true;
    setState({ status: "loading" });
    collabSetting()
      .then((s) => {
        if (!live || credentialRef.current !== gen) return;
        if (!s || typeof s.enabled !== "boolean") {
          setState({ status: "unavailable" });
          return;
        }
        setState({
          status: "ready",
          enabled: s.enabled,
          writable: s.writable !== false,
          busy: false,
        });
      })
      .catch(() => {
        if (live && credentialRef.current === gen) setState({ status: "unavailable" });
      });
    return () => {
      live = false;
    };
  }, [credential]);

  if (hideWhenUnavailable && state.status !== "ready") return null;

  const ready = state.status === "ready";
  const enabled = ready ? state.enabled : false;
  const busy = ready ? state.busy : false;
  const canWrite = ready && state.writable && !readOnlySession;

  const change = (next: boolean) => {
    if (!canWrite || busy) return;
    const gen = credential;
    setState({ status: "ready", enabled: next, writable: true, busy: true });
    setCollabEnabled(next)
      .then((s) => {
        if (credentialRef.current !== gen) return;
        setState({
          status: "ready",
          enabled: s.enabled,
          writable: s.writable !== false,
          busy: false,
        });
        void messagingSourcesStore.refresh();
      })
      .catch((e) => {
        if (credentialRef.current !== gen) return;
        setState((prev) =>
          prev.status === "ready" ? { ...prev, enabled: !next, busy: false } : prev,
        );
        toast(errorText(e), "error");
      });
  };

  const rows = (
    <>
      <Row
        icon={grouped ? undefined : "users"}
        anchor="messages-collab"
        label={
          grouped ? (
            t("settings-messages.collab_label")
          ) : (
            <span className="inline-flex flex-wrap items-center gap-1.5">
              <span>{t("settings-messages.collab_label")}</span>
              <SettingMetaBadge kind="server" />
            </span>
          )
        }
        hint={t("settings-messages.collab_hint")}
        wrapHint
      >
        <Switch
          on={enabled}
          disabled={!canWrite || busy}
          onChange={change}
          label={t("settings-messages.collab_label")}
        />
      </Row>
      {ready && enabled && (
        <CollabLarkRows canWrite={canWrite} credential={credential} showIcons={!grouped} />
      )}
    </>
  );

  if (grouped) {
    return (
      <Group
        title={t("settings-messages.collab_group")}
        anchor="messages-collab"
        footer={t("settings-messages.collab_footer")}
      >
        {rows}
      </Group>
    );
  }

  return rows;
}

/** Roundtables from Feishu groups (#24839): off by default; needs a template group with a chair and another Agent. */
function CollabLarkRows({
  canWrite,
  credential,
  showIcons,
}: {
  canWrite: boolean;
  credential: string;
  showIcons: boolean;
}) {
  const credentialRef = useRef(credential);
  credentialRef.current = credential;
  const [lark, setLark] = useState<CollabLarkSetting | null>(null);
  const [groups, setGroups] = useState<CollabGroup[]>([]);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    const gen = credential;
    let live = true;
    setLark(null);
    setGroups([]);
    Promise.all([collabLarkSetting(), listCollabGroups()])
      .then(([s, g]) => {
        if (!live || credentialRef.current !== gen) return;
        if (!s || typeof s.enabled !== "boolean") {
          setLark(null);
          return;
        }
        setLark(s);
        setGroups(Array.isArray(g?.groups) ? g.groups : []);
      })
      .catch(() => {
        if (live && credentialRef.current === gen) setLark(null);
      });
    return () => {
      live = false;
    };
  }, [credential]);

  if (!lark) return null;

  const hasTemplate = Boolean(lark.template_group_id?.trim());
  const templateMissingFromList = hasTemplate && !groups.some((g) => g.id === lark.template_group_id);

  const save = (input: { enabled?: boolean; template_group_id?: string }) => {
    if (!canWrite || busy) return;
    const gen = credential;
    const before = lark;
    setLark({ ...lark, ...input });
    setBusy(true);
    setCollabLark(input)
      .then((s) => {
        if (credentialRef.current !== gen) return;
        setLark(s);
      })
      .catch((e) => {
        if (credentialRef.current !== gen) return;
        setLark(before);
        toast(errorText(e), "error");
      })
      .finally(() => {
        if (credentialRef.current === gen) setBusy(false);
      });
  };

  return (
    <>
      <Row
        icon={showIcons ? "chat" : undefined}
        anchor="messages-collab-lark"
        label={t("settings-messages.collab_lark_label")}
        hint={t("settings-messages.collab_lark_hint")}
        wrapHint
      >
        <Switch
          on={lark.enabled}
          disabled={!canWrite || busy || (!lark.enabled && !hasTemplate)}
          onChange={(on) => save({ enabled: on, template_group_id: lark.template_group_id })}
          label={t("settings-messages.collab_lark_label")}
        />
      </Row>
      <Row
        anchor="messages-collab-lark-template"
        label={t("settings-messages.collab_lark_template")}
        hint={t("settings-messages.collab_lark_template_hint")}
        wrapHint
        stackOnNarrow
      >
        <select
          value={lark.template_group_id}
          disabled={!canWrite || busy}
          onChange={(e) => save({ template_group_id: e.target.value })}
          className={cx(settingsFieldClass, "min-w-40 max-sm:w-full")}
          aria-label={t("settings-messages.collab_lark_template")}
        >
          <option value="">{t("settings-messages.collab_lark_template_none")}</option>
          {templateMissingFromList && (
            <option value={lark.template_group_id}>{lark.template_group_id}</option>
          )}
          {groups.map((g) => (
            <option key={g.id} value={g.id}>
              {g.name}
            </option>
          ))}
        </select>
      </Row>
    </>
  );
}
