// Settings › Messages (/settings?tab=messaging): vendor-neutral settings for the Messages entry,
// per-source messaging toggles (discovered dynamically via GET /api/v1/messaging), personal AI assistants,
// and opt-in coding Agents. Kept per browser; does not depend on any single connector extension.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { collabSetting, setCollabEnabled } from "../../lib/collab";
import {
  setMessagesCodingMix,
  setMessagesHome,
  setMessagesMix,
  setMessagingSourceEnabled,
  useDisabledMessagingSources,
  useMessagesCodingMix,
  useMessagesHome,
  useMessagesMix,
} from "../../lib/messages-prefs";
import { messagingSourcesStore, resolveMessagingCapabilities, useMessagingSources } from "../../lib/messaging-sources";
import { showTurnedOnPage } from "../../lib/sidebar-pages";
import { Icon } from "../../ui/icons";
import { toast } from "../../ui/atoms";
import { Group, Pill, Switch } from "./SettingsParts";

/** Group collaboration (#18605): a hub-wide switch, off by default; on, its groups are a Messages source. */
function CollabSwitch() {
  const [state, setState] = useState<{ enabled: boolean; ready: boolean; busy: boolean }>({ enabled: false, ready: false, busy: false });
  useEffect(() => {
    let live = true;
    collabSetting()
      .then((s) => { if (live) setState({ enabled: s.enabled, ready: true, busy: false }); })
      .catch(() => { if (live) setState((x) => ({ ...x, ready: false })); });
    return () => { live = false; };
  }, []);
  const change = (next: boolean) => {
    setState((x) => ({ ...x, enabled: next, busy: true }));
    setCollabEnabled(next)
      .then((s) => {
        setState({ enabled: s.enabled, ready: true, busy: false });
        void messagingSourcesStore.refresh();
      })
      .catch((e) => {
        setState((x) => ({ ...x, enabled: !next, busy: false }));
        toast(errorText(e));
      });
  };
  return (
    <Group title={t("settings-messages.collab_group")} anchor="messages-collab" footer={t("settings-messages.collab_footer")}>
      <div className="flex items-center gap-3 px-4 py-2.5" data-settings-row="messages-collab">
        <div className="min-w-0 flex-1">
          <div className="text-meta text-ink">{t("settings-messages.collab_label")}</div>
          <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-messages.collab_hint")}</div>
        </div>
        <Switch on={state.enabled} disabled={!state.ready || state.busy} onChange={change} label={t("settings-messages.collab_label")} />
      </div>
    </Group>
  );
}

export function MessagesSettings() {
  const on = useMessagesHome();
  const mix = useMessagesMix();
  const codingMix = useMessagesCodingMix();
  const disabled = useDisabledMessagingSources();
  const discovered = useMessagingSources(true);

  return (
    <>
      <p className="mb-5 px-1 text-tree-row leading-relaxed text-ink-3">
        {t("settings-messages.intro")}
      </p>

      <Group title={t("settings-messages.entry_group")} anchor="messages-entry">
        <div className="flex items-center gap-3 px-4 py-2.5" data-settings-row="messages-home">
          <div className="min-w-0 flex-1">
            <div className="text-meta text-ink">{t("settings-messages.show_label")}</div>
            <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-messages.show_hint")}</div>
          </div>
          <Switch on={on} onChange={(next) => { setMessagesHome(next); if (next) showTurnedOnPage("messages"); }} label={t("settings-messages.show_label")} />
        </div>
      </Group>

      <Group
        title={t("settings-messages.sources_group")}
        anchor="messages-sources"
        footer={t("settings-messages.sources_footer")}
      >
        {!discovered.loaded && discovered.loading ? (
          <div className="px-4 py-3 text-submeta text-ink-3">{t("settings-messages.sources_loading")}</div>
        ) : discovered.sources.length === 0 ? (
          <div className="px-4 py-3">
            <div className="text-meta text-ink">{t("settings-messages.sources_empty")}</div>
            <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-messages.sources_empty_hint")}</div>
          </div>
        ) : (
          discovered.sources.map((src) => {
            const caps = resolveMessagingCapabilities(src);
            const enabled = !disabled.includes(src.id);
            return (
              <div
                key={src.id}
                data-messaging-source={src.id}
                className="flex items-center gap-3 px-4 py-2.5"
              >
                <span className="flex size-8 shrink-0 items-center justify-center rounded-[8px] bg-field text-ink-2">
                  <Icon name="chat" size={14} />
                </span>
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2">
                    <span className="truncate text-meta font-medium text-ink">{src.name}</span>
                    <Pill>{caps.isReadOnly ? t("settings-messages.source_read_only") : t("settings-messages.source_interactive")}</Pill>
                  </div>
                  <div className="mt-0.5 truncate text-submeta text-ink-3">
                    {t("settings-messages.source_toggle_hint", { name: src.name })}
                  </div>
                </div>
                <Switch
                  on={enabled}
                  onChange={(next) => setMessagingSourceEnabled(src.id, next)}
                  label={src.name}
                />
              </div>
            );
          })
        )}
      </Group>

      <CollabSwitch />

      <Group
        title={t("settings-messages.agents_group")}
        anchor="messages-agents"
        footer={t("settings-messages.agents_footer")}
      >
        <div className="flex items-center gap-3 px-4 py-2.5" data-settings-row="messages-mix-agents">
          <div className="min-w-0 flex-1">
            <div className="text-meta text-ink">{t("settings-messages.mix_label")}</div>
            <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-messages.mix_hint")}</div>
          </div>
          <Switch on={mix} onChange={setMessagesMix} label={t("settings-messages.mix_label")} />
        </div>
        <div className="flex items-center gap-3 px-4 py-2.5" data-settings-row="messages-mix-coding">
          <div className="min-w-0 flex-1">
            <div className="text-meta text-ink">{t("settings-messages.coding_mix_label")}</div>
            <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-messages.coding_mix_hint")}</div>
          </div>
          <Switch on={codingMix} onChange={setMessagesCodingMix} label={t("settings-messages.coding_mix_label")} />
        </div>
      </Group>
    </>
  );
}
