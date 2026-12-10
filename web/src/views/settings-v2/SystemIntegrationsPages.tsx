// Settings v2 System & Integrations domain pages (#23508 PR 4):
// - IntegrationsPage: preserves lazy Integrations boundary, split-pane layout, onPageWide reset, and back callbacks.
// - ModulesPage: module toggles (lazy ConfigurationForm) + in-place subpages (dedicated VoiceMeetingsSubpage,
//   weekly-review, task-workspace via ModuleSettingsPage) without mounting the monolithic AssistantSettings.
// - DevicesPage: integrates paired Devices, DesktopSettings, This Browser (About), and local device preference guidance.
// - HubPage: integrates HubSettings, HubList, RecoverySettings subpage, and AgentGroup.
import { Suspense, useMemo, useEffect, useSyncExternalStore } from "react";
import { moduleFeaturesSource } from "../../core/module-features";
import { ModuleSettingsPage } from "../../core/ModuleSettingsPage";
import { t } from "../../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { lazyPage } from "../../lib/lazy-page";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import type { IntegrationsRoute, IntegrationView } from "../../lib/settings-href";
import { settingsPrefill } from "../../lib/settings-prefill";
import { Loading, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { HubList } from "../Hubs";
import { About } from "../settings/About";
import { Devices } from "../settings/Devices";
import { AgentGroup } from "../settings/AgentGroup";
import { ReadGroup } from "../settings/ReadGroup";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { DesktopSettings } from "../settings/DesktopSettings";
import { HubSettings } from "../settings/HubSettings";
import { ManagerModulesPanel } from "../settings/ManagerModulesPanel";
import { decodeIntegrationsRoute } from "../settings/integrations/compat/legacy-routes";
import { VoiceMeetingsSections, type VoiceMeetingsTransport } from "../settings/integrations/VoiceMeetingsSettings";
import { RecoverySettings } from "../settings/RecoverySettings";
import { Group, Row, SettingsHint } from "../settings/SettingsParts";
import { enabledModuleSubpages, type V2CategoryId, type V2ModuleSubpageMeta } from "./registry";

const Integrations = lazyPage(() => import("../settings/Integrations").then((m) => m.Integrations));
const LabsSettings = lazyPage(() => import("../settings/Labs").then((m) => m.LabsSettings));
const ModuleFeaturesForm = lazyPage(() =>
  import("../settings/configuration/ConfigurationForm").then((m) => m.ConfigurationForm),
);

// ── 1. Integrations ────────────────────────────────────────────────────

export interface IntegrationsPageProps {
  integration: IntegrationsRoute | undefined;
  integrationsSplit: boolean;
  phone: boolean;
  parentView: IntegrationView | undefined;
  search: string;
  onGoBack: () => void;
  onOpenIntegration: (
    next: IntegrationsRoute,
    action?: "push" | "replace" | "root",
  ) => void;
  onPageWide: (wide: boolean) => void;
  onOpenSettingsUrl: (url: string, owner?: string) => void;
}

export function IntegrationsPage({
  integration,
  integrationsSplit,
  phone,
  parentView,
  search,
  onGoBack,
  onOpenIntegration,
  onPageWide,
  onOpenSettingsUrl,
}: IntegrationsPageProps) {
  useEffect(() => () => onPageWide(false), [onPageWide]);
  const route = integration ?? decodeIntegrationsRoute("integrations", null);

  return (
    <div
      data-settings-v2-page="integrations"
      className={integrationsSplit ? "flex h-full min-h-0 min-w-0 flex-1 overflow-hidden" : undefined}
    >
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
    </div>
  );
}

// ── 2. Modules (+ Voice & Meetings, Weekly Review, Task Workspace) ─────

export interface ModulesPageProps {
  activeModuleSub: V2ModuleSubpageMeta | null;
  linkedManager: string | undefined;
  onOpenModule: (moduleId: string) => void;
  onBackToModules?: () => void;
  /** Only set true when rendered outside SettingsV2Shell (which already owns the top ← Modules button). */
  showInlineBack?: boolean;
}

export function ModulesPage({
  activeModuleSub,
  linkedManager,
  onOpenModule,
  onBackToModules,
  showInlineBack = false,
}: ModulesPageProps) {
  if (activeModuleSub) {
    return (
      <div data-settings-v2-page="modules-subpage" data-settings-v2-module-subpage={activeModuleSub.id}>
        {showInlineBack && onBackToModules && (
          <button
            type="button"
            data-settings-subpage-back=""
            onClick={onBackToModules}
            className="sv2-subpage-back"
          >
            <Icon name="chevronLeft" size={12} stroke={2.2} />
            <span>{t("settings-v2.back_to_modules")}</span>
          </button>
        )}
        {activeModuleSub.kind === "voice-meetings" ? (
          <VoiceMeetingsSubpage manager={linkedManager} />
        ) : (
          <ModuleSettingsPage tab={activeModuleSub.id} manager={linkedManager} />
        )}
      </div>
    );
  }

  const features = moduleFeaturesSource();
  const moduleSubpages = enabledModuleSubpages();

  return (
    <div data-settings-v2-page="modules">
      <ManagerModulesPanel manager={linkedManager} />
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
      {features ? (
        <div className="mb-6" data-settings-group="optional-features">
          <Suspense fallback={<Loading />}>
            <ModuleFeaturesForm source={features} />
          </Suspense>
        </div>
      ) : (
        moduleSubpages.length === 0 && (
          <Group anchor="optional-features" title={t("settings-v2.cat_modules")}>
            <SettingsHint>{t("settings-v2.modules_empty_hint")}</SettingsHint>
          </Group>
        )
      )}
    </div>
  );
}

export function VoiceMeetingsSubpage({ manager }: { manager?: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => <VoiceMeetingsLegacyHost key={`${target}:${owner}`} manager={target} owner={owner} />}
    </ConfigurationManager>
  );
}

function VoiceMeetingsLegacyHost({ manager, owner }: { manager: string; owner: string }) {
  const transport = useMemo<VoiceMeetingsTransport>(() => ({
    read: <T,>(path: string) => api<T>(path, { headers: { [MANAGER_HEADER]: manager } }),
    put: <T,>(path: string, json: unknown) =>
      api<T>(path, { method: "PUT", headers: { [MANAGER_HEADER]: manager }, json }),
  }), [manager]);
  return <VoiceMeetingsSections manager={manager} owner={owner} scope="all" transport={transport} />;
}

// ── 3. Devices ─────────────────────────────────────────────────────────

export function DevicesPage({ onNavigate }: { onNavigate: (cat: V2CategoryId) => void }) {
  return (
    <div data-settings-v2-page="devices">
      <Devices />
      <DesktopSettings />
      <About />
      <Group anchor="device-local-prefs" title={t("settings-v2.devices_local_title")}>
        <Row
          icon="sun"
          anchor="device-local-appearance"
          label={t("settings-v2.devices_local_appearance")}
          hint={t("settings-v2.devices_local_appearance_hint")}
          onClick={() => onNavigate("appearance")}
        />
        <Row
          icon="keyboard"
          anchor="device-local-shortcuts"
          label={t("settings-v2.devices_local_shortcuts")}
          hint={t("settings-v2.devices_local_shortcuts_hint")}
          onClick={() => onNavigate("shortcuts")}
        />
        <Row
          icon="shield"
          anchor="device-local-scope"
          label={t("settings-v2.devices_local_scope")}
          hint={t("settings-v2.devices_local_scope_hint")}
        >
          <Pill>{t("settings-v2.devices_local_badge")}</Pill>
        </Row>
      </Group>
    </div>
  );
}

// ── 4. Hub (+ Recovery subpage) ────────────────────────────────────────

export function HubPage({
  isRecoverySubpage,
  onOpenRecovery,
  onBackToHub,
}: {
  isRecoverySubpage: boolean;
  onOpenRecovery: () => void;
  onBackToHub: () => void;
}) {
  if (isRecoverySubpage) {
    return (
      <div data-settings-v2-page="hub-recovery">
        <RecoverySettings onBack={onBackToHub} />
      </div>
    );
  }

  return (
    <div data-settings-v2-page="hub">
      <HubSettings onOpenRecovery={onOpenRecovery} />
      <HubList />
      <AgentGroup />
      <ReadGroup />
    </div>
  );
}

// ── 5. Labs ───────────────────────────────────────────────────────────

export function LabsPage() {
  return (
    <div data-settings-v2-page="labs">
      <Suspense fallback={<Loading />}>
        <LabsSettings />
      </Suspense>
    </div>
  );
}
