import type { ReactNode } from "react";

// Keep existing destinations available during the foundation rollout (#23352).
export default function SettingsV2Entry({ children }: { children: ReactNode }) {
  return children;
}
