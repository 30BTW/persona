// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { plainErrorText } from "./plain-error-text";

describe("plainErrorText", () => {
  it.each([
    [
      "The service ran into a problem. Try again later. (HTTP 500)",
      "The service ran into a problem. Try again later.",
    ],
    [
      "The service ran into a problem. Try again later. (HTTP 500, req-1)",
      "The service ran into a problem. Try again later.",
    ],
    [
      "服务出现异常，请稍后重试。（HTTP 500）",
      "服务出现异常，请稍后重试。",
    ],
    [
      "服务未能完成此次请求，请稍后重试。（HTTP 500，req-1）",
      "服务未能完成此次请求，请稍后重试。",
    ],
    [
      "サービスで問題が発生しました。（HTTP 502, req-1）",
      "サービスで問題が発生しました。",
    ],
    // Mixed bracket forms are still a trailing diagnostic tail.
    ["Hub sentence (HTTP 500）", "Hub sentence"],
    ["Hub sentence（HTTP 500)", "Hub sentence"],
  ])("keeps the Hub sentence and strips the trailing status tail for %s", (raw, expected) => {
    expect(plainErrorText(new Error(raw))).toBe(expected);
  });

  it("falls back to the original text when the whole message is only the status tail", () => {
    expect(plainErrorText(new Error("(HTTP 500)"))).toBe("(HTTP 500)");
    expect(plainErrorText(new Error("（HTTP 500）"))).toBe("（HTTP 500）");
  });

  it("leaves unrelated parenthetical text untouched", () => {
    expect(plainErrorText(new Error("Couldn't save: offline (retrying)"))).toBe(
      "Couldn't save: offline (retrying)",
    );
  });
});
