// Category content renderer for Settings v2 (#23352):
// Polished Appearance & Shortcuts pages plus seamless real Persona components across all 14 other categories
// and in-place Modules subpages (zero blank pages, lazy loading for heavy tabs).
import { Suspense, useSyncExternalStore } from "react";
import { moduleFeaturesSource } from "../../core/module-features";
import { ModuleSettingsPage } from "../../core/ModuleSettingsPage";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import type { IntegrationsRoute, IntegrationView } from "../../lib/settings-href";
import { settingsPrefill } from "../../lib/settings-prefill";
import { Loading } from "../../ui/atoms";
import { HubList } from "../Hubs";
import { PageBoundary } from "../PageBoundary";
import { About, AgentPreferences, AgentSections, Devices, Models } from "../SettingsLegacy";
import { AgentGroup } from "../settings/AgentGroup";
import { AgentsDisplayRow } from "../settings/AgentsDisplayRow";
import { AssistantSettings } from "../settings/AssistantSettings";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { DevModeRows } from "../settings/DevModeSettings";
import { HerdrSessions } from "../settings/HerdrSessions";
import { HiddenAgentDirs } from "../settings/HiddenAgentDirs";
import { HubSettings } from "../settings/HubSettings";
import { decodeIntegrationsRoute } from "../settings/integrations/compat/legacy-routes";
import type { ModelsPage } from "../settings/models-pages";
import { ModelsSettings } from "../settings/ModelsSettings";
import { AGENT_KINDS, type AgentTab, type SettingsSection } from "../settings/nav";
import { RecoverySettings } from "../settings/RecoverySettings";
import { Group, Row } from "../settings/SettingsParts";
import { ShortcutSettings } from "../settings/ShortcutSettings";
import { AppearancePage } from "./AppearancePage";
import { AssistantPage } from "./AssistantPage";
import { AutomationPage } from "./AutomationPage";
import { GeneralPage } from "./GeneralPage";
import { KnowledgePage } from "./KnowledgePage";
import { MemoryPage } from "./MemoryPage";
import { NotificationsPage } from "./NotificationsPage";
import { PermissionsPage } from "./PermissionsPage";
import { enabledModuleSubpages, type V2CategoryId, type V2ModuleSubpageMeta } from "./registry";

const Integrations = lazyPage(() => import("../settings/Integrations").then((m) => m.Integrations));
const LabsSettings = lazyPage(() => import("../settings/Labs").then((m) => m.LabsSettings));
const ModuleFeaturesForm = lazyPage(() => import("../settings/configuration/ConfigurationForm").then((m) => m.ConfigurationForm));
const Repositories = lazyPage(() => import("../settings/Repositories").then((m) => m.Repositories));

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
      return <GeneralPage onModel={() => onNavigate("models", { sub: "translate", view: "uses" })} />;
    case "appearance":
      return <AppearancePage />;
    case "notifications":
      return <NotificationsPage />;
    case "shortcuts":
      return <ShortcutSettings />;
    case "assistant":
      return <AssistantPage manager={linkedManager} onIntegrations={() => onNavigate("integrations")} />;
    case "memory":
      return (
        <MemoryPage
          manager={linkedManager}
          onOpenPermissions={() => onNavigate("safety", { anchor: "safety-approvals" })}
        />
      );
    case "knowledge":
      return <KnowledgePage manager={linkedManager} />;
    case "automation":
      return (
        <AutomationPage
          manager={linkedManager}
          onTriageModel={() => onNavigate("models", { sub: "agent.triage", view: "uses" })}
          onOpenTaskWorkspace={() => onNavigate("modules", { sub: "task-workspace" })}
        />
      );
    case "safety":
      return <PermissionsPage manager={linkedManager} />;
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
