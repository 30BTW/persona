import { t } from "../../i18n";
import { countUnmetModelLedSettings, type ModelLedCompanionSnapshot } from "../../lib/model-led-bundle";
import { Button } from "../../ui/atoms";
import { Row } from "./SettingsParts";

export function ModelLedBundleEntryRow({
  info,
  busy,
  disabled,
  onOpen,
}: {
  info: ModelLedCompanionSnapshot | null | undefined;
  busy?: boolean;
  disabled?: boolean;
  onOpen: () => void;
}) {
  if (!info || info.orchestration_policy !== "model_led") return null;
  const unmet = countUnmetModelLedSettings(info);
  const hint = unmet > 0
    ? t("settings-assistantsettings.model_led_bundle_entry_hint_pending", { count: unmet })
    : t("settings-assistantsettings.model_led_bundle_entry_hint_ready");
  return (
    <Row
      anchor="model-led-bundle"
      label={t("settings-assistantsettings.model_led_bundle_entry_title")}
      hint={hint}
      wrapHint
      wrapLabel
      stackOnNarrow
    >
      <Button
        size="sm"
        className="pointer-coarse:min-h-11"
        busy={busy}
        disabled={disabled}
        onClick={onOpen}
      >
        {t("settings-assistantsettings.model_led_bundle_entry_button")}
      </Button>
    </Row>
  );
}
