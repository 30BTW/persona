// Settings categories contributed by enabled feature modules (core/module-host.ts `settingsTabs`): loaded with Settings
// rather than on the first screen.
import type { State } from "../lib/store";
import { modulePagesVisible, registeredModules, type ModuleSettingsTab } from "./module-host";

/** The enabled modules' Settings categories for the named (or selected) assistant. */
export function enabledSettingsTabs(s?: Pick<State, "features" | "loaded">, manager?: string): (ModuleSettingsTab & { module: string })[] {
  return registeredModules().filter((d) => modulePagesVisible(d, s, manager)).flatMap((d) => (d.settingsTabs ?? []).map((tab) => ({ ...tab, module: d.id })));
}
