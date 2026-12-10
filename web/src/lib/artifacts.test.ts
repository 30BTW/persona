import { describe, expect, it } from "vitest";
import { artifactStatePageUsage, artifactStateScopeUsage, type ArtifactStateUsageDTO } from "./artifacts";

const USAGE: ArtifactStateUsageDTO = {
  mine_bytes: 120,
  mine_keys: 2,
  public_read_bytes: 96,
  public_read_keys: 1,
  guest_append_bytes: 421,
  guest_append_keys: 2,
};

describe("page data usage", () => {
  it("reads each scope's bytes and keys, visitors' entries included", () => {
    expect(artifactStateScopeUsage(USAGE, "mine")).toEqual({ bytes: 120, keys: 2 });
    expect(artifactStateScopeUsage(USAGE, "public-read")).toEqual({ bytes: 96, keys: 1 });
    expect(artifactStateScopeUsage(USAGE, "guest-append")).toEqual({ bytes: 421, keys: 2 });
  });

  it("sums a page's usage across every scope, so the parts add up to the page's total", () => {
    const total = artifactStatePageUsage(USAGE);
    expect(total).toEqual({ bytes: 637, keys: 5 });
    const parts = (["mine", "public-read", "guest-append"] as const).map((scope) => artifactStateScopeUsage(USAGE, scope));
    expect(parts.reduce((sum, part) => sum + part.bytes, 0)).toBe(total.bytes);
    expect(parts.reduce((sum, part) => sum + part.keys, 0)).toBe(total.keys);
  });

  it("counts only visitors' entries on a page that holds nothing else", () => {
    const visitorsOnly: ArtifactStateUsageDTO = {
      mine_bytes: 0,
      mine_keys: 0,
      public_read_bytes: 0,
      public_read_keys: 0,
      guest_append_bytes: 421,
      guest_append_keys: 2,
    };
    expect(artifactStatePageUsage(visitorsOnly)).toEqual({ bytes: 421, keys: 2 });
  });

  it("reads a hub that predates visitors' entries as holding none", () => {
    const older: ArtifactStateUsageDTO = { mine_bytes: 10, mine_keys: 1, public_read_bytes: 5, public_read_keys: 1 };
    expect(artifactStateScopeUsage(older, "guest-append")).toEqual({ bytes: 0, keys: 0 });
    expect(artifactStatePageUsage(older)).toEqual({ bytes: 15, keys: 2 });
  });
});
