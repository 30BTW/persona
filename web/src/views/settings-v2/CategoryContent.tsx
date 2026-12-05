// Category content renderer for Settings v2 (#23352):
// Polished Appearance & Shortcuts pages plus seamless real Persona components across all 14 other categories
// and in-place Modules subpages (zero blank pages, lazy loading for heavy tabs).
import { Suspense, useCallback, useState, useSyncExternalStore } from "react";
import { moduleFeaturesSource } from "../../core/module-features";
import { ModuleSettingsPage } from "../../core/ModuleSettingsPage";
import { t } from "../../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import { setMainChatReturnPosition, useMainChatReturnPosition } from "../../lib/main-chat-return";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { setNeedsYouAutoOpen, useNeedsYouAutoOpen } from "../../lib/needs-you-auto-open";
import type { IntegrationsRoute, IntegrationView } from "../../lib/settings-href";
import { settingsPrefill } from "../../lib/settings-prefill";
import { showTurnedOnPage } from "../../lib/sidebar-pages";
import { setStarredEnabled, useStarredSetting } from "../../lib/starred-summary";
import { Loading } from "../../ui/atoms";
import { setReplyMotionEnabled, useReplyMotionSetting } from "../../ui/stream/motion";
import { PersonaPicker } from "../assistant/PersonaPicker";
import { HubList } from "../Hubs";
import { PageBoundary } from "../PageBoundary";
import { About, AgentPreferences, AgentSections, Devices, LocalApprovalSettings, Models } from "../SettingsLegacy";
import { AccountLanguageRow } from "../settings/AccountLanguageRow";
import { AgentGroup } from "../settings/AgentGroup";
import { AgentsDisplayRow } from "../settings/AgentsDisplayRow";
import { AssistantSettings } from "../settings/AssistantSettings";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { DesktopSettings } from "../settings/DesktopSettings";
import { DevModeRows } from "../settings/DevModeSettings";
import { DirectionNotes, directionNotesDeps } from "../settings/DirectionNotes";
import { HerdrSessions } from "../settings/HerdrSessions";
import { HiddenAgentDirs } from "../settings/HiddenAgentDirs";
import { HubSettings } from "../settings/HubSettings";
import { decodeIntegrationsRoute } from "../settings/integrations/compat/legacy-routes";
import { KnowledgeSelection } from "../settings/KnowledgeSelection";
import { LanguageRow } from "../settings/LanguageRow";
import { ManagersSettings } from "../settings/ManagersSettings";
import type { ModelsPage } from "../settings/models-pages";
import { ModelsSettings } from "../settings/ModelsSettings";
import { AGENT_KINDS, type AgentTab, type SettingsSection } from "../settings/nav";
import { NotificationSettings } from "../settings/NotificationSettings";
import { RecoverySettings } from "../settings/RecoverySettings";
import { SafetyApprovalsSettings } from "../settings/SafetyApprovalsSettings";
import { SavedPrompts } from "../settings/SavedPrompts";
import { Group, Row, Switch } from "../settings/SettingsParts";
import { ShortcutSettings } from "../settings/ShortcutSettings";
import { SkillsGroup } from "../settings/Skills";
import { StartPageGroup } from "../settings/StartPage";
import { TranslationSettings } from "../settings/TranslationSettings";
import { TriageSettings } from "../settings/TriageSettings";
import { AppearancePage } from "./AppearancePage";
import { enabledModuleSubpages, type V2CategoryId, type V2ModuleSubpageMeta } from "./registry";

const Integrations = lazyPage(() => import("../settings/Integrations").then((m) => m.Integrations));
const LabsSettings = lazyPage(() => import("../settings/Labs").then((m) => m.LabsSettings));
const MessagesSettings = lazyPage(() => import("../settings/MessagesSettings").then((m) => m.MessagesSettings));
const ModuleFeaturesForm = lazyPage(() => import("../settings/configuration/ConfigurationForm").then((m) => m.ConfigurationForm));
const Repositories = lazyPage(() => import("../settings/Repositories").then((m) => m.Repositories));
const InboxTwinSettings = lazyPage(() => import("../settings/InboxTwinSettings").then((m) => m.InboxTwinSettings));
const OutboundMessages = lazyPage(() => import("../settings/OutboundMessages").then((m) => m.OutboundMessages));
const StandingAuthorizations = lazyPage(() => import("../settings/StandingAuthorizations").then((m) => m.StandingAuthorizations));

export interface CategoryContentProps {
  category: V2CategoryId;
  sub: string | null;
  activeModuleSub: V2ModuleSubpageMeta | null;
  isRecoverySubpage: boolean;
  modelsPage: ModelsPage;
  agentSection: SettingsSection | null;
  manager: string | undefined;
  linkedManager: string | undefined;
  scrollAnchor: string | null;
  search: string;
  phone: boolean;
  integration: IntegrationsRoute | undefined;
  integrationsSplit: boolean;
  parentView: IntegrationView | undefined;
  onNavigate: (cat: V2CategoryId, opts?: { sub?: string | null; view?: ModelsPage; anchor?: string }) => void;
  onOpenIntegration: (next: IntegrationsRoute, action?: "push" | "replace" | "root", conflictingHref?: string, anchor?: string) => void;
  onGoBack: () => void;
  onPageWide: (wide: boolean) => void;
  onOpenSettingsUrl: (url: string, owner?: string) => void;
}

export function CategoryContent({
  category,
  sub,
  activeModuleSub,
  isRecoverySubpage,
  modelsPage,
  agentSection,
  manager,
  linkedManager,
  scrollAnchor,
  search,
  phone,
  integration,
  integrationsSplit,
  parentView,
  onNavigate,
  onOpenIntegration,
  onGoBack,
  onPageWide,
  onOpenSettingsUrl,
}: CategoryContentProps) {
  switch (category) {
    case "general":
      return <GeneralV2 onModel={() => onNavigate("models", { sub: "translate", view: "uses" })} />;
    case "appearance":
      return <AppearancePage />;
    case "notifications":
      return (
        <>
          <NotificationSettings />
          <Suspense fallback={<Loading />}>
            <MessagesSettings />
          </Suspense>
        </>
      );
    case "shortcuts":
      return <ShortcutSettings />;
    case "assistant":
      return (
        <>
          <Group title={t("settings.avatar")} footer={t("settings.avatar_footer")} anchor="avatar">
            <PersonaPicker onExtensions={() => onNavigate("integrations")} />
          </Group>
          <section data-settings-group="managers">
            <ManagersSettings />
          </section>
          <AssistantSettings bare manager={linkedManager} revealAnchor={scrollAnchor} />
        </>
      );
    case "memory":
      return <MemoryV2 manager={linkedManager} />;
    case "knowledge":
      return <KnowledgeSelection manager={linkedManager} />;
    case "automation":
      return (
        <AutomationV2
          manager={linkedManager}
          revealAnchor={scrollAnchor}
          onTriageModel={() => onNavigate("models", { sub: "agent.triage", view: "uses" })}
        />
      );
    case "safety":
      return <SafetyV2 manager={linkedManager} />;
    case "models":
      return (
        <ModelsSettings
          requested={modelsPage}
          onPage={(view) => onNavigate("models", { view })}
          manager={manager}
          providers={<Models />}
          purpose={sub}
          onPurpose={(id) => onNavigate("models", id ? { sub: id } : { view: "uses" })}
          onProviders={() => onNavigate("models", { view: "connections", anchor: "settings-providers" })}
          onJump={(target) => {
            if (target === "providers") onNavigate("models", { view: "connections", anchor: "settings-providers" });
            else if (target.startsWith("purpose:")) onNavigate("models", { sub: target.slice("purpose:".length) });
            else if (target.startsWith("agent:")) {
              const ag = target.slice("agent:".length);
              if ((AGENT_KINDS as readonly string[]).includes(ag)) {
                onNavigate("agents", { anchor: `settings-${ag as AgentTab}` });
              }
            }
          }}
        />
      );
    case "agents":
      return <AgentsV2 section={agentSection} manager={linkedManager} />;
    case "integrations": {
      const route = integration ?? decodeIntegrationsRoute("integrations", null);
      return (
        <Suspense fallback={integrationsSplit ? <div className="px-4 py-5"><Loading /></div> : <Loading />}>
          <Integrations
            route={route}
            prefill={settingsPrefill(search)}
            twoCol={integrationsSplit}
            headerBack={phone}
            parentView={parentView}
            onBack={onGoBack}
            onOpen={onOpenIntegration}
            onPageWide={onPageWide}
            onSettings={onOpenSettingsUrl}
          />
        </Suspense>
      );
    }
    case "modules":
      if (activeModuleSub?.kind === "voice-meetings") {
        return <AssistantSettings bare manager={linkedManager} revealAnchor={scrollAnchor ?? "meetings"} />;
      }
      if (activeModuleSub?.kind === "module-tab") {
        return <ModuleSettingsPage tab={activeModuleSub.id} manager={linkedManager} />;
      }
      return <ModulesV2 onOpenModule={(modId) => onNavigate("modules", { sub: modId })} />;
    case "devices":
      return (
        <>
          <Devices />
          <HubList />
          <About />
        </>
      );
    case "hub":
      if (isRecoverySubpage) return <RecoverySettings onBack={() => onNavigate("hub")} />;
      return (
        <>
          <HubSettings onOpenRecovery={() => onNavigate("hub", { sub: "recovery" })} />
          <AgentGroup />
          <Group title={t("settings.about_persona")} anchor="about-persona">
            <Row label={t("settings.source_code")} stackOnNarrow>
              <a
                href="https://github.com/nwverse/persona"
                target="_blank"
                rel="noopener noreferrer"
                className="touch-hit break-all text-accent-ink underline underline-offset-2"
              >
                github.com/nwverse/persona
              </a>
            </Row>
            <DevModeRows />
          </Group>
        </>
      );
    case "labs":
      return (
        <Suspense fallback={<Loading />}>
          <LabsSettings />
        </Suspense>
      );
    default:
      return null;
  }
}

function GeneralV2({ onModel }: { onModel: () => void }) {
  const starred = useStarredSetting();
  const autoOpenNeedsYou = useNeedsYouAutoOpen();
  const replyMotion = useReplyMotionSetting();
  const returnPosition = useMainChatReturnPosition();

  return (
    <>
      <Group title={t("settings-v2.section_language")} anchor="general-basics">
        <LanguageRow />
        <AccountLanguageRow />
      </Group>

      <section id="settings-translation" className="scroll-mt-4">
        <TranslationSettings onConfigure={onModel} />
      </section>

      <StartPageGroup />

      <Group title={t("settings-v2.section_main_chat")} anchor="chat-behavior">
        <Row label={t("settings.reply_motion")} hint={t("settings.reply_motion_hint")} wrapHint anchor="reply-motion">
          <Switch on={replyMotion} onChange={setReplyMotionEnabled} label={t("settings.reply_motion")} />
        </Row>
        <Row label={t("settings.starred_messages")} hint={t("settings.starred_messages_hint")} wrapHint anchor="starred-messages">
          <Switch
            on={starred}
            onChange={(on) => {
              setStarredEnabled(on);
              if (on) showTurnedOnPage("starred");
            }}
            label={t("settings.starred_messages")}
          />
        </Row>
        <Row label={t("settings.needs_you_auto_open")} hint={t("settings.needs_you_auto_open_hint")} wrapHint stackOnNarrow anchor="needs-you-auto-open">
          <Switch on={autoOpenNeedsYou} onChange={setNeedsYouAutoOpen} label={t("settings.needs_you_auto_open")} />
        </Row>
        <Row label={t("settings.main_chat_return_position")} hint={t("settings.main_chat_return_position_hint")} wrapHint stackOnNarrow anchor="main-chat-return-position">
          <select
            value={returnPosition}
            onChange={(e) => setMainChatReturnPosition(e.target.value === "restore" ? "restore" : "latest")}
            aria-label={t("settings.main_chat_return_position")}
            className="sv2-select-field max-sm:w-full"
          >
            <option value="latest">{t("settings.main_chat_return_latest")}</option>
            <option value="restore">{t("settings.main_chat_return_restore")}</option>
          </select>
        </Row>
      </Group>

      <DesktopSettings />
    </>
  );
}

function MemoryV2({ manager }: { manager?: string }) {
  return (
    <>
      <SavedPrompts />
      <ConfigurationManager manager={manager}>
        {(target) => {
          const scopedApi: typeof api = (path, init) =>
            api(path, { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: target } });
          return (
            <>
              <SkillsGroup manager={target} />
              <DirectionNotes deps={directionNotesDeps(scopedApi)} />
            </>
          );
        }}
      </ConfigurationManager>
    </>
  );
}

function AutomationV2({
  manager,
  revealAnchor,
  onTriageModel,
}: {
  manager?: string;
  revealAnchor?: string | null;
  onTriageModel: () => void;
}) {
  return (
    <>
      <ConfigurationManager manager={manager}>
        {(target) => (
          <Suspense fallback={<Loading />}>
            <InboxTwinSettings manager={target} />
          </Suspense>
        )}
      </ConfigurationManager>
      <TriageSettings onModel={onTriageModel} />
      <AssistantSettings bare manager={manager} revealAnchor={revealAnchor} />
    </>
  );
}

function SafetyV2({ manager }: { manager?: string }) {
  const [outboundRevision, setOutboundRevision] = useState(0);
  const changed = useCallback(() => setOutboundRevision((n) => n + 1), []);

  return (
    <>
      <LocalApprovalSettings />
      <SafetyApprovalsSettings manager={manager} />
      <ConfigurationManager manager={manager}>
        {(target) => (
          <>
            <PageBoundary page="outbound-messages">
              <Suspense fallback={<Loading />}>
                <OutboundMessages manager={target} changed={changed} />
              </Suspense>
            </PageBoundary>
            <PageBoundary page="standing-authorizations">
              <Suspense fallback={<Loading />}>
                <StandingAuthorizations key={`${target}:${outboundRevision}`} manager={target} />
              </Suspense>
            </PageBoundary>
          </>
        )}
      </ConfigurationManager>
    </>
  );
}

function AgentsV2({ section, manager }: { section: SettingsSection | null; manager?: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <>
      <AgentPreferences />
      <Group title={t("settings-v2.section_list_display")} anchor="agents-display">
        <AgentsDisplayRow />
      </Group>
      <HiddenAgentDirs />
      <HerdrSessions />
      <ConfigurationManager manager={manager}>
        {(target) => (
          <PageBoundary page="repositories">
            <Suspense fallback={<Group title={t("settings-repositories.title")}><Loading /></Group>}>
              <Repositories key={`${target}:${owner}`} manager={target} owner={owner} defaultExpanded />
            </Suspense>
          </PageBoundary>
        )}
      </ConfigurationManager>
      <AgentSections section={section} />
    </>
  );
}

function ModulesV2({ onOpenModule }: { onOpenModule: (moduleId: string) => void }) {
  const features = moduleFeaturesSource();
  const moduleSubpages = enabledModuleSubpages();

  return (
    <>
      {moduleSubpages.length > 0 && (
        <Group anchor="enabled-modules" title={t("settings-v2.section_module_settings")}>
          {moduleSubpages.map((mod) => (
            <Row
              key={mod.id}
              icon={mod.icon}
              anchor={`module-entry-${mod.id}`}
              label={mod.label()}
              hint={mod.hint()}
              onClick={() => onOpenModule(mod.id)}
            />
          ))}
        </Group>
      )}
      {features && (
        <div className="mb-6" data-settings-group="optional-features">
          <Suspense fallback={<Loading />}>
            <ModuleFeaturesForm source={features} />
          </Suspense>
        </div>
      )}
    </>
  );
}
