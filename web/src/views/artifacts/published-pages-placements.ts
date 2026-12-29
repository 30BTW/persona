// The Published pages toolbar and its cards (`PublishedPages.tsx`).
import type { FixedPlacementBinding } from "../../lib/ui-placements-fixed";

export const publishedPagesPlacementBinding = {
  region: "core/extensions.published-pages-toolbar",
  entries: {
    "core/extensions.published-refresh": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/extensions.published-filter": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/extensions.published-sign-out": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/extensions.published-delete": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;
