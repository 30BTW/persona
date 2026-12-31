import { describe, expect, it } from "vitest";
import { i18nEarly, i18nRest, startI18n, t } from "../i18n";
import { bulkMessage } from "./inbox-writes";

describe("Inbox messages during startup", () => {
  it.each(["en", "zh-Hans", "ja"] as const)("keeps early failures available while bulk messages wait in %s", async (lang) => {
    let release!: () => void;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    await startI18n(lang, () => gate);
    const bulk = () => bulkMessage("done", { changed: [], skipped: [], unchanged: [] });
    try {
      expect(t("lib-inbox.ix_persona_asks")).not.toContain("lib-inbox.");
      await i18nEarly();
      for (const key of ["lib-inbox.done_failed", "lib-inbox.undone_failed"]) {
        expect(t(key, { error: "offline" })).toContain("offline");
      }
      expect(bulk).toThrow(/before the rest of the catalog/);
      expect(t("lib-inbox.undo")).not.toContain("lib-inbox.");
    } finally {
      release();
      await i18nRest();
    }
    expect(bulk()).not.toContain("lib-inbox.");
    expect(t("lib-inbox.undo")).not.toContain("lib-inbox.");
    expect(t("lib-inbox.clean_failed", { error: "offline" })).toContain("offline");
  });
});
