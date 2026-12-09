import { lazy, type ComponentProps } from "react";

const SettingsV2Entry = lazy(() => import("./settings-v2/SettingsV2Entry"));

export function Settings(props: ComponentProps<typeof SettingsV2Entry>) {
  return <SettingsV2Entry {...props} />;
}
