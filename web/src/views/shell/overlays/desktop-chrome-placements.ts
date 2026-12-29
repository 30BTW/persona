// Search beside the macOS window buttons (`MacChrome.tsx`) and the split stage's layouts (`SplitStage.tsx`).
import type { FixedPlacementBinding } from "../../../lib/ui-placements-fixed";

export const desktopChromePlacementBinding = {
  region: "core/shell.desktop-and-spatial-chrome",
  entries: {
    "core/shell.desktop-search": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/shell.split-stage-presets": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;
