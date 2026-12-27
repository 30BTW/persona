// The layout choice at the top of the workbench: Standard, Compact, and the person's own arrangement once there is one.
import { t } from "../../../i18n";
import type { UIPlacementTemplate } from "../../../lib/ui-placements-wire";
import { Icon, type IconName } from "../../../ui/icons";
import type { WorkbenchController } from "./useWorkbenchController";

const CHOICES: readonly { id: UIPlacementTemplate; icon: IconName; label: string; hint: string }[] = [
  { id: "standard", icon: "grid", label: "settings-ui-layout.template_standard", hint: "settings-ui-layout.template_standard_hint" },
  { id: "compact", icon: "leaf", label: "settings-ui-layout.template_compact", hint: "settings-ui-layout.template_compact_hint" },
  { id: "custom", icon: "sliders-horizontal", label: "settings-ui-layout.template_custom", hint: "settings-ui-layout.template_custom_hint" },
];

export function TemplateSwitch({ template, canWrite }: { template: WorkbenchController["template"]; canWrite: boolean }) {
  if (!template.available) return null;
  return (
    <div className="uil-seg uil-template-switch" role="group" aria-label={t("settings-ui-layout.template_group_aria")} data-testid="uil-template-switch">
      {CHOICES.filter(({ id }) => id !== "custom" || template.hasCustom).map(({ id, icon, label, hint }) => (
        <button
          key={id}
          type="button"
          className="uil-seg-btn"
          data-template-btn={id}
          aria-pressed={template.mode === id}
          title={t(hint)}
          disabled={!canWrite}
          onClick={() => void template.choose(id)}
        >
          <Icon name={icon} size={12} />
          <span>{t(label)}</span>
        </button>
      ))}
    </div>
  );
}
