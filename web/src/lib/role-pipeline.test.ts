import { describe, expect, it } from "vitest";
import { shortHead } from "./role-pipeline";

describe("role pipeline", () => {
  it("names commits by a short prefix", () => {
    expect(shortHead("0123456789abcdef0123456789abcdef01234567")).toBe("0123456789");
    expect(shortHead(undefined)).toBe("");
  });
});
