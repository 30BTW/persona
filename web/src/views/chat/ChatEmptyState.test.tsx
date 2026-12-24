// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import { initI18n, t } from "../../i18n";
import early from "../../i18n/early-namespaces.json";
import { ChatEmptyState, type ChatEmptyStateProps } from "./ChatEmptyState";

function subtitle(props: Pick<ChatEmptyStateProps, "assistant" | "cwd">): string {
  const html = renderToStaticMarkup(<ChatEmptyState {...props} onPick={() => {}} />);
  const document = new DOMParser().parseFromString(html, "text/html");
  const text = document.querySelector("p")?.textContent;
  expect(text).toBeTruthy();
  return text ?? "";
}

it.each(["zh-Hans", "en", "ja"])("separates Assistant and programming subtitles in %s", async (lang) => {
  await initI18n(lang);

  const assistant = subtitle({ assistant: true });
  expect(assistant).toBe(t("chat-emptystate.assistant_subtitle"));
  expect(assistant).not.toMatch(/[/@]|Agent|Prompt/i);

  const programming = subtitle({ assistant: false });
  expect(programming).toBe(t("chat-emptystate.subtitle"));
  expect(programming).toContain("/");
  expect(programming).toContain("@");

  expect(early).toContain("chat-emptystate.assistant_subtitle");
});

it("keeps the shortened working directory instead of either subtitle", async () => {
  await initI18n("en");
  expect(subtitle({ assistant: false, cwd: "/tmp/project" })).toBe("/tmp/project");
});
