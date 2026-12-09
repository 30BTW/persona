import { lazy, useRef, type ComponentProps } from "react";
import { useStore } from "../lib/store";
import { Settings as LegacySettings } from "./SettingsLegacy";

export { assistantFooter } from "./SettingsLegacy";
export { LauncherDetailDialog } from "./settings/ModelProviders";

const SettingsV2Entry = lazy(() => import("./settings-v2/SettingsV2Entry"));

export function Settings(props: ComponentProps<typeof LegacySettings>) {
  const assistant = useStore((state) => state.assistant);
  const enabled = assistant?.settings_v2 === true;
  // Preserve the entry URL across a brief pre-hello mount so v2-only tabs (e.g. ?tab=modules) survive cold reload.
  const coldHref = useRef<string | null>(
    assistant === null && typeof location !== "undefined" ? location.pathname + location.search + location.hash : null,
  );
  if (assistant !== null && coldHref.current !== null) {
    const saved = coldHref.current;
    coldHref.current = null;
    if (enabled && typeof location !== "undefined" && saved !== location.pathname + location.search + location.hash) {
      history.replaceState(history.state, "", saved);
    }
  }
  return enabled ? <SettingsV2Entry {...props} /> : <LegacySettings {...props} />;
}
