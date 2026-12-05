// Settings v2 polished Agents page (Refs #23508):
// Frequency-ordered high-cohesion cards with 1:1 <Group> right-rail TOC registration:
// 1. Agent Preferences (opening mode, terminal view, sidebar terminals, details, workflow board)
// 2. List Display (AgentsDisplayRow: turn changes, BotMux, tab naming, sorting, unread behavior)
// 3. Repositories (lazy-loaded Repositories card)
// 4. CLI Engines (single tabbed card across Claude Code / Codex / Antigravity / omp / Grok)
// 5. Agent Folders (HiddenAgentDirs) & Named Sessions (HerdrSessions) when computers exist
import { Suspense, useEffect, useState, useSyncExternalStore, type KeyboardEvent } from "react";
import { t } from "../../i18n";
import { AGENT_TEXT } from "../../lib/agent-settings";
import { ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { setAgentDetails, useAgentDetails } from "../../lib/context-usage";
import { useScopedMachines } from "../../lib/current-assistant";
import { lazyPage } from "../../lib/lazy-page";
import { showTurnedOnPage } from "../../lib/sidebar-pages";
import { setSidebarTerminals, useSidebarTerminals } from "../../lib/sidebar-terminals";
import { useStore } from "../../lib/store";
import { setWorkspaceBoardEnabled, useWorkspaceBoardSetting } from "../../lib/workspace-board-setting";
import { Loading, Spinner, toast } from "../../ui/atoms";
import { PageBoundary } from "../PageBoundary";
import { AgentOpenRow } from "../settings/AgentOpenSetting";
import { AgentsDisplayRow } from "../settings/AgentsDisplayRow";
import { AgentSettings } from "../settings/AgentSettings";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { HerdrSessions } from "../settings/HerdrSessions";
import { HiddenAgentDirs } from "../settings/HiddenAgentDirs";
import { AGENT_KINDS, type AgentTab, type SettingsSection } from "../settings/nav";
import { Group, Row, RowFailed, Switch } from "../settings/SettingsParts";
import { TerminalModeRow } from "../settings/TerminalModeSetting";

const Repositories = lazyPage(() => import("../settings/Repositories").then((m) => m.Repositories));

export interface AgentsPageProps {
  section: SettingsSection | null;
  manager?: string;
}

function isAgentTab(section: SettingsSection | null): section is AgentTab {
  return section !== null && (AGENT_KINDS as readonly string[]).includes(section);
}

export function AgentsPage({ section, manager }: AgentsPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  const machines = useScopedMachines();

  return (
    <div className="sv2-agents-page" data-sv2-agents-page="">
      <AgentPreferencesCard />

      <Group title={t("settings-v2.section_list_display")} anchor="agents-display">
        <AgentsDisplayRow />
      </Group>

      <ConfigurationManager manager={manager}>
        {(target) => (
          <PageBoundary page="repositories">
            <Suspense
              fallback={
                <Group title={t("settings-repositories.title")} anchor="repositories">
                  <Loading />
                </Group>
              }
            >
              <Repositories key={`${target}:${owner}`} manager={target} owner={owner} defaultExpanded />
            </Suspense>
          </PageBoundary>
        )}
      </ConfigurationManager>

      <AgentEnginesCard section={section} />

      <HiddenAgentDirs />

      {machines.length > 0 && (
        <Group title={t("settings-v2.section_named_sessions")} anchor="herdr-sessions">
          <div className="sv2-flat-groups sv2-herdr-card" data-sv2-flat-groups="" data-sv2-herdr-card="">
            <HerdrSessions />
          </div>
        </Group>
      )}
    </div>
  );
}

function AgentPreferencesCard() {
  const workBrowserReady = useStore((s) => s.features.includes("sessions_dimensions"));
  const sidebarTerminals = useSidebarTerminals();
  const agentDetails = useAgentDetails();

  return (
    <Group title={t("settings.agent_preferences")} anchor="agent-preferences">
      <AgentOpenRow />
      <TerminalModeRow />
      {!workBrowserReady && (
        <Row label={t("settings.sidebar_terminals")} hint={t("settings.sidebar_terminals_hint")} wrapHint>
          <Switch on={sidebarTerminals} onChange={setSidebarTerminals} label={t("settings.sidebar_terminals")} />
        </Row>
      )}
      <Row label={t("context.details")} hint={t("context.details_hint")} wrapHint anchor="agent-details">
        <Switch on={agentDetails} onChange={setAgentDetails} label={t("context.details")} />
      </Row>
      <WorkflowBoardRow />
    </Group>
  );
}

function WorkflowBoardRow() {
  const board = useWorkspaceBoardSetting();
  const toggle = (on: boolean) => {
    if (on) showTurnedOnPage("workspace-board");
    void setWorkspaceBoardEnabled(on).catch((e) => toast(errorText(e), "error"));
  };
  const missing = board.error instanceof ApiError && board.error.status === 404;
  const readonly = board.enabled !== null && !board.canWrite && !board.error;

  if (board.enabled === null && board.error) {
    return (
      <RowFailed
        text={t("workspaceboard.setting_failed", { error: errorText(board.error) })}
        retry={t("workspaceboard.retry")}
        onRetry={() => void board.retry()}
      />
    );
  }

  return (
    <Row
      anchor="workflow-board"
      label={t("workspace-board.setting_label")}
      hint={
        missing
          ? t("workspaceboard.setting_unsupported")
          : readonly
            ? t("workspace-board.setting_readonly")
            : t("workspace-board.setting_hint")
      }
      wrapHint={missing}
    >
      {board.enabled === null ? (
        <Spinner />
      ) : missing ? undefined : (
        <Switch
          on={board.enabled}
          onChange={toggle}
          disabled={readonly}
          label={t("workspace-board.setting_label")}
        />
      )}
    </Row>
  );
}

function AgentEnginesCard({ section }: { section: SettingsSection | null }) {
  const [activeAgent, setActiveAgent] = useState<AgentTab>(() => (isAgentTab(section) ? section : "claude"));

  useEffect(() => {
    if (isAgentTab(section)) setActiveAgent(section);
  }, [section]);

  const handleTabKeyDown = (e: KeyboardEvent<HTMLButtonElement>, index: number) => {
    let nextIndex = -1;
    if (e.key === "ArrowRight") nextIndex = (index + 1) % AGENT_KINDS.length;
    else if (e.key === "ArrowLeft") nextIndex = (index - 1 + AGENT_KINDS.length) % AGENT_KINDS.length;
    else if (e.key === "Home") nextIndex = 0;
    else if (e.key === "End") nextIndex = AGENT_KINDS.length - 1;
    if (nextIndex < 0) return;
    e.preventDefault();
    const nextAgent = AGENT_KINDS[nextIndex];
    setActiveAgent(nextAgent);
    document.getElementById(`settings-${nextAgent}`)?.focus();
  };

  return (
    <Group title={t("settings-v2.section_cli_engines")} anchor="agent-engines">
      <div className="sv2-engine-bar">
        <div role="tablist" aria-label={t("settings-v2.section_cli_engines")} className="sv2-engine-tabs">
          {AGENT_KINDS.map((id, index) => {
            const selected = activeAgent === id;
            return (
              <button
                key={id}
                id={`settings-${id}`}
                type="button"
                role="tab"
                tabIndex={selected ? 0 : -1}
                aria-selected={selected}
                aria-controls={`settings-${id}-panel`}
                data-agent-engine-tab={id}
                onClick={() => setActiveAgent(id)}
                onKeyDown={(e) => handleTabKeyDown(e, index)}
                className="sv2-engine-tab"
              >
                {AGENT_TEXT[id].name}
              </button>
            );
          })}
        </div>
        <p className="sv2-engine-hint">{t("settings-v2.agents_engines_hint")}</p>
      </div>
      <div
        id={`settings-${activeAgent}-panel`}
        role="tabpanel"
        aria-labelledby={`settings-${activeAgent}`}
        className="sv2-flat-groups"
        data-sv2-flat-groups=""
        data-agent-engine-panel={activeAgent}
      >
        <AgentSettings key={activeAgent} agent={activeAgent} />
      </div>
    </Group>
  );
}
