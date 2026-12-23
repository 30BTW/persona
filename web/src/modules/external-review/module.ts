// The external reviews module's descriptor: authenticated static review snapshots (/r/<token>),
// Review Center (/review-center), and document/message external review publish & manage actions.
//
// Strictly opt-in (`defaultOff: true`): active only when a live online hub announces both "modules"
// and "module.external-review". Fail-closed before handshake, while connecting/disconnected/switching,
// with stale caches, and on older hubs without "modules".
import { byLanguage, t, type CatalogModule } from "../../i18n";
import { moduleFeature } from "../../core/module-flags";
import type { ModuleDescriptor } from "../../core/module-host";

export const externalReviewFeature = moduleFeature("external-review");

export const externalReview: ModuleDescriptor = {
  id: "external-review",
  feature: externalReviewFeature,
  defaultOff: true,
  title: () => t("external-review.module_title"),
  description: () => t("external-review.module_desc"),
  i18nNamespaces: ["external-review"],
  locales: byLanguage(import.meta.glob<CatalogModule>("../../i18n/locales/*/_meta.json", { query: "?catalog=module-external-review" })),
  load: () => Promise.resolve({}),
};
