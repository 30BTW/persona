import { SettingsV2Shell } from "./SettingsV2Shell";

// Loaded on demand when Settings opens, including on a cold deep link before the assistant profile arrives.
export default function SettingsV2Entry({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  return <SettingsV2Shell onToggleSidebar={onToggleSidebar} />;
}
