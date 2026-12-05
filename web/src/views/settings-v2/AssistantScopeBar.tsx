// Multi-assistant scope switcher bar for assistant-scoped Settings v2 categories (#23352).
// Hidden automatically in single-assistant mode to keep everyday UI uncluttered.
import { t } from "../../i18n";
import { chooseManager, useShownManager } from "../../lib/manager-choice";
import { multiManager, statusLine, useRoster } from "../../lib/managers";
import { AssistantAvatar } from "../../ui/AssistantAvatar";

export function AssistantScopeBar({ assistantScoped }: { assistantScoped?: boolean }) {
  const roster = useRoster();
  const currentId = useShownManager();

  if (!assistantScoped || !roster || !multiManager(roster)) return null;

  const current = roster.managers.find((m) => m.id === currentId) ?? roster.managers[0];
  if (!current) return null;

  return (
    <div data-settings-scope-bar="" className="sv2-scope-bar">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <span className="sv2-scope-label">{t("settings-v2.scope_configuring")}</span>
        <div className="flex flex-wrap items-center gap-1" role="tablist" aria-label={t("settings-nav.switch_label")}>
          {roster.managers.map((m) => {
            const active = m.id === current.id;
            const st = statusLine(m);
            return (
              <button
                key={m.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => chooseManager(m.id === roster.default ? null : m.id)}
                className="sv2-scope-pill"
              >
                <AssistantAvatar
                  id={m.id}
                  name={m.name}
                  isDefault={m.id === roster.default}
                  size={16}
                  status={st.tone}
                  ring="ring-inset"
                />
                <span className="sv2-scope-name truncate">{m.name}</span>
                {!m.online && <span className="sv2-scope-offline">{t("settings-v2.scope_offline")}</span>}
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );
}
