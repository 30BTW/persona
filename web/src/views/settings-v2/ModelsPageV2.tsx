// Settings v2 polished Models page (Refs #23508):
// Reuses native ModelsSettings + Models (preserving sub-view switching, purpose/translation jumps,
// and ProviderWizard/ProviderImport lazy boundaries) with unified 13.5px L2 headings and compact captions.
// Context compaction settings live solely in Automation (AutomationPage.tsx).
import { Models } from "../settings/ModelProviders";
import type { OpenIntegrationHandler } from "../settings/extension-detail-jump";
import type { ModelsPage } from "../settings/models-pages";
import { ModelsSettings } from "../settings/ModelsSettings";
import { AGENT_KINDS, type AgentTab } from "../settings/nav";
import type { V2CategoryId } from "./registry";

export interface ModelsPageV2Props {
  requested: ModelsPage;
  manager?: string;
  linkedManager?: string;
  purpose: string | null;
  onNavigate: (cat: V2CategoryId, opts?: { sub?: string | null; view?: ModelsPage; anchor?: string }) => void;
  onOpenIntegration?: OpenIntegrationHandler;
}

export function ModelsPageV2({
  requested,
  manager,
  linkedManager,
  purpose,
  onNavigate,
  onOpenIntegration,
}: ModelsPageV2Props) {
  return (
    <div className="sv2-models-page" data-sv2-models-page="">
      <ModelsSettings
        requested={requested}
        onPage={(view) => onNavigate("models", { view })}
        manager={linkedManager ?? manager}
        providers={({ catalog, manager: activeManager, onOpenIntegration: openIntegration }) => (
          <Models catalog={catalog} manager={activeManager} onOpenIntegration={openIntegration} />
        )}
        purpose={purpose}
        onPurpose={(id) => onNavigate("models", id ? { sub: id } : { view: "uses" })}
        onProviders={() => onNavigate("models", { view: "connections", anchor: "settings-providers" })}
        onOpenIntegration={onOpenIntegration}
        onJump={(target) => {
          if (target === "providers") {
            onNavigate("models", { view: "connections", anchor: "settings-providers" });
          } else if (target.startsWith("purpose:")) {
            onNavigate("models", { sub: target.slice("purpose:".length) });
          } else if (target.startsWith("agent:")) {
            const ag = target.slice("agent:".length);
            if ((AGENT_KINDS as readonly string[]).includes(ag)) {
              onNavigate("agents", { anchor: `settings-${ag as AgentTab}` });
            }
          }
        }}
      />
    </div>
  );
}
