// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { formatStandingBytes, profileReadAllowed } from "./MemoryPage";

describe("formatStandingBytes", () => {
  it.each([
    [4096, "4 KB"],
    [8192, "8 KB"],
    [16384, "16 KB"],
    [12288, "12 KB"],
    [1536, "1.5 KB"],
    [1234, "1.2 KB"],
    [512, "512 B"],
  ])("formats %i bytes as %s", (bytes, label) => {
    expect(formatStandingBytes(bytes)).toBe(label);
  });
});

describe("profileReadAllowed", () => {
  it("accepts a read whose sequence still matches and the page is alive", () => {
    expect(profileReadAllowed(0, 0, { aborted: false, mounted: true })).toBe(true);
  });

  it("rejects a read that overlapped a newer assistant mutation", () => {
    // A toggle or About Me save bumped the mutation sequence after this read started.
    expect(profileReadAllowed(0, 1, { aborted: false, mounted: true })).toBe(false);
    expect(profileReadAllowed(1, 2, { aborted: false, mounted: true })).toBe(false);
  });

  it("rejects an aborted read or an unmounted page regardless of sequence", () => {
    expect(profileReadAllowed(1, 1, { aborted: true, mounted: true })).toBe(false);
    expect(profileReadAllowed(1, 1, { aborted: false, mounted: false })).toBe(false);
  });
});
