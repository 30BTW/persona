import { lazyPage } from "../../../lib/lazy-page";

// Home imports only this tiny registration. The data-aware card, its models and its charts arrive as one
// deferred chunk; ExtensionChart remains independently lazy through OverviewChart/view-sections-lazy.
export const AttentionCard = lazyPage(() => import("./AttentionCard").then((m) => m.AttentionMetricsCard), { idle: true });
