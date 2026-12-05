import { lazy, type ComponentProps } from "react";
import { useStore } from "../lib/store";
import { Settings as LegacySettings } from "./SettingsLegacy";

export { assistantFooter, LauncherDetailDialog } from "./SettingsLegacy";

const SettingsV2Entry = lazy(() => import("./settings-v2/SettingsV2Entry"));

export function Settings(props: ComponentProps<typeof LegacySettings>) {
  const enabled = useStore((state) => state.assistant?.settings_v2 === true);
  const legacy = <LegacySettings {...props} />;
  return enabled ? <SettingsV2Entry>{legacy}</SettingsV2Entry> : legacy;
}
