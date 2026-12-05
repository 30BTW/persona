import { SettingsV2Shell } from "./SettingsV2Shell";

// Lazy Settings v2 entry point (#23352), loaded only when the assistant's settings_v2 flag is on.
export default function SettingsV2Entry({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  return <SettingsV2Shell onToggleSidebar={onToggleSidebar} />;
}
