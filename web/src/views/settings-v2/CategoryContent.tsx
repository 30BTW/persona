// Category content renderer for Settings v2 (#23352, #23508, #24153):
// Routes all 18 Settings v2 categories and in-place subpages to their polished pages
// while preserving lazy boundaries for heavy tabs.
import { Suspense } from "react";
import { lazyPage } from "../../lib/lazy-page";
import type { IntegrationsRoute, IntegrationView } from "../../lib/settings-href";
import { Loading } from "../../ui/atoms";
import { PageBoundary } from "../PageBoundary";
import type { ModelsPage } from "../settings/models-pages";
import type { SettingsSection } from "../settings/nav";
import { ShortcutSettings } from "../settings/ShortcutSettings";
import { AgentsPage } from "./AgentsPage";
import { AppearancePage } from "./AppearancePage";
import { AssistantPage } from "./AssistantPage";
import { AutomationPage } from "./AutomationPage";
import { GeneralPage } from "./GeneralPage";
import { KnowledgePage } from "./KnowledgePage";
import { MemoryPage } from "./MemoryPage";
import { ModelsPageV2 } from "./ModelsPageV2";
import { NotificationsPage } from "./NotificationsPage";
import { PermissionsPage } from "./PermissionsPage";
import { RepositoriesPage } from "./RepositoriesPage";
import { SkillsPage } from "./SkillsPage";
import { DevicesPage, HubPage, IntegrationsPage, LabsPage, ModulesPage } from "./SystemIntegrationsPages";
import type { V2CategoryId, V2ModuleSubpageMeta } from "./registry";

const AdmissionSettingsPage = lazyPage(() =>
  import("./AdmissionSettingsPage").then((m) => m.AdmissionSettingsPage),
);

export interface CategoryNavigationOptions {
  sub?: string | null;
  view?: ModelsPage;
  anchor?: string;
  manager?: string;
}

export interface CategoryContentProps {
  category: V2CategoryId;
  sub: string | null;
  activeModuleSub: V2ModuleSubpageMeta | null;
  isRecoverySubpage: boolean;
  isAdmissionSubpage?: boolean;
  modelsPage: ModelsPage;
  agentSection: SettingsSection | null;
  manager: string | undefined;
  linkedManager: string | undefined;
  search: string;
  phone: boolean;
  integration: IntegrationsRoute | undefined;
  integrationsSplit: boolean;
  parentView: IntegrationView | undefined;
  onNavigate: (cat: V2CategoryId, opts?: CategoryNavigationOptions) => void;
  onOpenIntegration: (next: IntegrationsRoute, action?: "push" | "replace" | "root") => void;
  onGoBack: () => void;
  onPageWide: (wide: boolean) => void;
  onOpenSettingsUrl: (url: string, owner?: string) => void;
}

export function CategoryContent({
  category,
  sub,
  activeModuleSub,
  isRecoverySubpage,
  isAdmissionSubpage = false,
  modelsPage,
  agentSection,
  manager,
  linkedManager,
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
  const navigateForAssistant: CategoryContentProps["onNavigate"] = (cat, opts) =>
    onNavigate(cat, { ...opts, manager: linkedManager });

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
      return <AssistantPage manager={linkedManager} onIntegrations={() => navigateForAssistant("integrations")} />;
    case "memory":
      return (
        <MemoryPage
          manager={linkedManager}
          onOpenPermissions={() => navigateForAssistant("safety", { anchor: "safety-approvals" })}
        />
      );
    case "knowledge":
      return <KnowledgePage manager={linkedManager} />;
    case "automation":
      if (isAdmissionSubpage) {
        return (
          <PageBoundary page="admission">
            <Suspense fallback={<Loading />}>
              <AdmissionSettingsPage manager={linkedManager} />
            </Suspense>
          </PageBoundary>
        );
      }
      return (
        <AutomationPage
          manager={linkedManager}
          onTriageModel={() => navigateForAssistant("models", { sub: "agent.triage", view: "uses" })}
          onOpenTaskWorkspace={() => navigateForAssistant("modules", { sub: "task-workspace" })}
          onOpenModules={() => navigateForAssistant("modules", { anchor: "manager-modules" })}
          onOpenAdmission={() => navigateForAssistant("automation", { sub: "admission" })}
        />
      );
    case "safety":
      return <PermissionsPage manager={linkedManager} />;
    case "models":
      return (
        <ModelsPageV2
          requested={modelsPage}
          manager={manager}
          linkedManager={linkedManager}
          purpose={sub}
          onNavigate={navigateForAssistant}
        />
      );
    case "agents":
      return <AgentsPage section={agentSection} />;
    case "repositories":
      return <RepositoriesPage manager={linkedManager} />;
    case "skills":
      return <SkillsPage manager={linkedManager} />;
    case "integrations":
      return (
        <IntegrationsPage
          integration={integration}
          integrationsSplit={integrationsSplit}
          phone={phone}
          parentView={parentView}
          search={search}
          onGoBack={onGoBack}
          onOpenIntegration={onOpenIntegration}
          onPageWide={onPageWide}
          onOpenSettingsUrl={onOpenSettingsUrl}
        />
      );
    case "modules":
      return (
        <ModulesPage
          activeModuleSub={activeModuleSub}
          linkedManager={linkedManager}
          onOpenModule={(modId) => onNavigate("modules", { sub: modId })}
          onBackToModules={() => onNavigate("modules")}
        />
      );
    case "devices":
      return <DevicesPage onNavigate={(cat) => onNavigate(cat)} />;
    case "hub":
      return (
        <HubPage
          isRecoverySubpage={isRecoverySubpage}
          onOpenRecovery={() => onNavigate("hub", { sub: "recovery" })}
          onBackToHub={() => onNavigate("hub")}
        />
      );
    case "labs":
      return <LabsPage />;
    default:
      return null;
  }
}
