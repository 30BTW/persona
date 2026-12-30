// Thin lazy boundary for Cmd+K Settings search & quick toggles.
// Keeps Settings modules out of Palette's direct idle-dynamic static closure so Rolldown keeps them in
// their existing shared chunks without adding entries to app-first's preload map.
export type {
  PaletteSettingsContext,
  QuickSettingControl,
  QuickSettingState,
  SettingRow,
  SettingsMoreRow,
} from "./SettingsSectionBody";

export const loadSettingsSection = () => import("./SettingsSectionBody");
