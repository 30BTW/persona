import { useSyncExternalStore } from "react";
import { uiLabStorageKey } from "./labs-catalog";
import { uiLabPreference } from "./ui-lab-preferences";

export const SESSION_INSIGHTS_LAB_KEY = uiLabStorageKey("session_insights");
const preference = uiLabPreference("session_insights");
export const sessionInsightsLab = preference.read;

export function useSessionInsightsLab(): boolean {
  return useSyncExternalStore(preference.subscribe, sessionInsightsLab, () => false);
}
