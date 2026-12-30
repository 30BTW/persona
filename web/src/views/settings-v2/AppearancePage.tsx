// Settings v2 polished Appearance page (#23352):
// Reuses all native LookSettings controls (3-way theme, 5x2 tone cards, 9-grid accent picker,
// frosted glass surface + translucency, font shared+local override & live preview, merged Sidebar Pages
// + Navigation & Icons, 6-grid turn loading styles) plus Settings scroll-mode and static Safe UI customization.
import { useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { setKeepPanelComposerOpen, useKeepPanelComposerOpen } from "../../lib/settings/panel-composer";
import { setHideReplyModelMismatch, useHideReplyModelMismatch } from "../../lib/settings/reply-model-warning";
import {
  readSettingsScrollMode,
  subscribeSettingsScrollMode,
  writeSettingsScrollMode,
} from "../../lib/settings/scroll-mode";
import { ExtensionThemePicker } from "../../ui/ExtensionThemePicker";
import { Button } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { setTheme, useTheme, type Theme } from "../theme";
import {
  AgentIconStyleRows,
  ChatWidthRows,
  ComposerQuotaWindowRow,
  ConversationTopicsBarRow,
  MessageReactionsRow,
  DirectionsOrderRow,
  FontRows,
  NavRailSideRow,
  PhoneNavRow,
  RecentChatsRow,
  ReplyHighlightRow,
  SidebarConversationTreeRow,
  SidebarIconsRow,
  SidebarTimeSortRow,
  SidebarUsageRow,
  SurfaceStyleRow,
  TextSizeRow,
  TrayHeightRow,
  ThemeColorPicker,
  ToneRow,
  TurnLoadingStyleRows,
} from "../settings/LookSettings";
import { ConversationPreview } from "../settings/AppearanceVisualPreviews";
import { CompactRowHints, Group, Row, Switch } from "../settings/SettingsParts";
import { SidebarPagesGroup } from "./AppearancePagesCard";
import { SettledFeatureSetting } from "../settings/SettledFeatureSetting";
import { PreferenceScopeControls } from "../settings/PreferenceScopeControls";
import { UsageSettingsRow } from "../settings/UsageSettingsRow";
import { WebShellPicker } from "../settings/WebShellPicker";
import { AppearanceCustomizationSection } from "./AppearanceCustomization";

export function AppearancePage({
  onOpenInterfaceLayout,
  manager,
}: { onOpenInterfaceLayout?: () => void; manager?: string } = {}) {
  const theme = useTheme();
  const keepOpen = useKeepPanelComposerOpen();
  const hideMismatch = useHideReplyModelMismatch();
  const scrollMode = useSyncExternalStore(subscribeSettingsScrollMode, readSettingsScrollMode, () => false);
  const themes: { k: Theme; label: string; icon: IconName }[] = [
    { k: "system", label: t("language.system"), icon: "monitor" },
    { k: "light", label: t("settings.theme_light"), icon: "sun" },
    { k: "dark", label: t("settings.theme_dark"), icon: "moon" },
  ];

  return (
    <>
      <Group title={t("settings.appearance")} anchor="appearance">
        <div className="flex flex-wrap gap-2 p-3" data-settings-row="theme">
          {themes.map((th) => (
            <button
              key={th.k}
              type="button"
              onClick={() => setTheme(th.k)}
              aria-pressed={theme === th.k}
              className="sv2-theme-btn"
            >
              <Icon name={th.icon} size={14} />
              {th.label}
            </button>
          ))}
        </div>
        <ToneRow />
        <ThemeColorPicker />
        <ReplyHighlightRow />
        <ExtensionThemePicker />
        <SurfaceStyleRow />
        <WebShellPicker />
        <TrayHeightRow />
      </Group>

      <Group title={t("ui-look.typography")} anchor="typography">
        <TextSizeRow />
        <ChatWidthRows />
        <FontRows />
      </Group>

      {onOpenInterfaceLayout && (
        <Group title={t("settings-v2.appearance_layout_card_title")} anchor="interface-layout-entry">
          <Row
            label={t("settings-v2.appearance_layout_card_row")}
            hint={t("settings-v2.appearance_layout_card_hint")}
            wrapHint
          >
            <Button size="sm" tone="secondary" onClick={onOpenInterfaceLayout}>
              {t("settings-v2.appearance_layout_card_action")}
            </Button>
          </Row>
        </Group>
      )}

      <SidebarPagesGroup />

      <Group title={t("ui-look.icons_and_nav")} anchor="icons-nav" collapsible>
        <AgentIconStyleRows />
        <SidebarIconsRow />
        <DirectionsOrderRow />
        <RecentChatsRow />
        <SidebarTimeSortRow />
        <SidebarConversationTreeRow />
        <SettledFeatureSetting target="appearance.sidebar-keep-place" manager={manager} />
        <SidebarUsageRow />
        <ComposerQuotaWindowRow />
        <UsageSettingsRow />
        <PhoneNavRow />
        <div>
          <CompactRowHints.Provider value={false}>
            <ConversationTopicsBarRow />
            <MessageReactionsRow />
            <NavRailSideRow />
          </CompactRowHints.Provider>
          <ConversationPreview />
        </div>
        <Row
          anchor="scroll-mode"
          label={t("settings-v2.scroll_mode_label")}
          hint={t("settings-v2.scroll_mode_hint")}
          wrapHint
        >
          <Switch
            on={scrollMode}
            onChange={(on) => writeSettingsScrollMode(on)}
            label={t("settings-v2.scroll_mode_label")}
          />
        </Row>
        <Row
          anchor="keep-panel-composer-open"
          label={t("settings-v2.keep_panel_composer_open")}
          hint={t("settings-v2.keep_panel_composer_open_hint")}
          wrapLabel
          wrapHint
        >
          <Switch on={keepOpen} onChange={setKeepPanelComposerOpen} label={t("settings-v2.keep_panel_composer_open")} />
        </Row>
        <Row
          anchor="hide-reply-model-mismatch"
          label={t("settings-v2.hide_reply_model_mismatch")}
          hint={t("settings-v2.hide_reply_model_mismatch_hint")}
          wrapLabel
          wrapHint
        >
          <Switch
            on={hideMismatch}
            onChange={setHideReplyModelMismatch}
            label={t("settings-v2.hide_reply_model_mismatch")}
          />
        </Row>
      </Group>

      <Group title={t("ui-look.turn_loading")} anchor="turn-loading" collapsible>
        <TurnLoadingStyleRows />
      </Group>

      <PreferenceScopeControls />

      <AppearanceCustomizationSection />
    </>
  );
}
