// Verified local bundle image assets, Tier 1 sanitizer profile, and interactive hover/click event checks (#22675).
import { describe, expect, it } from "vitest";
import { buildVerifiedBundleAssets, detectImageMediaType, normalizeBundleAssetPath, verifyBundleImageDataUrl } from "./bundle-assets";
import { frameMessageFits, guestEvent } from "./host";
import { LIMITS_CARD, LIMITS_EXTENSION_WEB } from "./limits";
import { BODY_ID } from "./protocol";
import { drawnAttr, LimitError, Sanitizer } from "./sanitize";

// Minimal valid 1x1 PNG, JPEG header, and WebP RIFF header payloads.
const VALID_PNG_DATA_URL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2dcAAAAASUVORK5CYII=";
const VALID_JPEG_DATA_URL = "data:image/jpeg;base64,/9j/4AAQSkZJRgABAQEASABIAAD/2wBDAP//////////////////////////////////////////////////////////////////////////////////////wgALCAABAAEBAREA/8QAFBABAAAAAAAAAAAAAAAAAAAAAP/aAAgBAQABPxA=";
const VALID_WEBP_DATA_URL = "data:image/webp;base64,UklGRh4AAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=";

describe("bundle asset path normalization and raster verification", () => {
  it("normalizes clean relative bundle paths and rejects traversal, schemes, and queries", () => {
    expect(normalizeBundleAssetPath("assets/tiles/5m.png")).toBe("assets/tiles/5m.png");
    expect(normalizeBundleAssetPath("./assets/tiles/5m.png")).toBe("assets/tiles/5m.png");
    expect(normalizeBundleAssetPath("assets/./tiles/5m.webp")).toBe("assets/tiles/5m.webp");

    for (const bad of [
      "",
      "/",
      "/etc/passwd",
      "../secret.png",
      "assets/../../secret.png",
      "assets\\tiles\\5m.png",
      "https://example.com/5m.png",
      "http://127.0.0.1/5m.png",
      "data:image/png;base64,AAAA",
      "javascript:alert(1)",
      "blob:https://example.com/1",
      "assets/tiles/5m.png?v=1",
      "assets/tiles/5m.png#frag",
      "assets/tiles/5m\u0000.png",
    ]) {
      expect(normalizeBundleAssetPath(bad), bad).toBeNull();
    }
  });

  it("verifies PNG, JPEG, and WebP magic bytes and rejects spoofed or SVG data URLs", () => {
    expect(verifyBundleImageDataUrl(VALID_PNG_DATA_URL)).toBe(VALID_PNG_DATA_URL);
    expect(verifyBundleImageDataUrl(VALID_JPEG_DATA_URL)).toBe(VALID_JPEG_DATA_URL);
    expect(verifyBundleImageDataUrl(VALID_WEBP_DATA_URL)).toBe(VALID_WEBP_DATA_URL);

    // SVG is never accepted even when base64-encoded
    expect(verifyBundleImageDataUrl("data:image/svg+xml;base64,PHN2Zz48c2NyaXB0Pjwvc2NyaXB0Pjwvc3ZnPg==")).toBeNull();
    // Spoofed media type (PNG header claiming JPEG, or HTML claiming PNG)
    expect(verifyBundleImageDataUrl("data:image/jpeg;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB")).toBeNull();
    expect(verifyBundleImageDataUrl("data:image/png;base64,PGh0bWw+PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0PjwvaHRtbD4=")).toBeNull();
    // Size cap enforced
    expect(verifyBundleImageDataUrl(VALID_PNG_DATA_URL, 32)).toBeNull();
  });

  it("detects exact image media types from raw byte headers", () => {
    expect(detectImageMediaType(new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]))).toBe("image/png");
    expect(detectImageMediaType(new Uint8Array([0xff, 0xd8, 0xff, 0xe0]))).toBe("image/jpeg");
    expect(detectImageMediaType(new Uint8Array([0x52, 0x49, 0x46, 0x46, 0, 0, 0, 0, 0x57, 0x45, 0x42, 0x50]))).toBe("image/webp");
    expect(detectImageMediaType(new Uint8Array([0x3c, 0x73, 0x76, 0x67]))).toBeNull();
  });

  it("builds a bounded verified map and drops unverified or oversized entries fail-closed", () => {
    const map = buildVerifiedBundleAssets(
      {
        "./assets/tiles/5m.png": VALID_PNG_DATA_URL,
        "assets/tiles/7p.webp": VALID_WEBP_DATA_URL,
        "../escape.png": VALID_PNG_DATA_URL,
        "assets/evil.svg": "data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=",
        "assets/spoof.png": "data:image/png;base64,PGh0bWw+PC9odG1sPg==",
      },
      { maxImageBytes: 4096, maxTotalBytes: 8192, maxCount: 10 },
    );
    expect([...map.keys()]).toEqual(["assets/tiles/5m.png", "assets/tiles/7p.webp"]);
    expect(map.get("assets/tiles/5m.png")).toBe(VALID_PNG_DATA_URL);
    expect(map.get("assets/tiles/7p.webp")).toBe(VALID_WEBP_DATA_URL);
  });
});

describe("Tier 1 extension Web sanitizer enhancements", () => {
  it("maps allowlisted local bundle image paths to verified data URLs while still blocking external URLs", () => {
    const assets = buildVerifiedBundleAssets({ "assets/tiles/5m.png": VALID_PNG_DATA_URL });
    const s = new Sanitizer({ limits: LIMITS_EXTENSION_WEB, bundleAssets: assets });
    const out = s.clean([
      ["t", BODY_ID, 0, [10, "img", [["src", "./assets/tiles/5m.png"], ["alt", "5m"]], [], "", {}]],
      ["t", BODY_ID, 0, [11, "img", [["src", "https://evil.example/5m.png"], ["alt", "evil"]], [], "", {}]],
      ["t", BODY_ID, 0, [12, "img", [["src", "assets/tiles/unlisted.png"], ["alt", "missing"]], [], "", {}]],
    ]);
    expect(out).toEqual([
      ["t", BODY_ID, 0, [10, "img", "", [["src", VALID_PNG_DATA_URL], ["alt", "5m"]], [], {}]],
      ["t", BODY_ID, 0, [11, "img", "", [["alt", "evil"]], [], {}]],
      ["t", BODY_ID, 0, [12, "img", "", [["alt", "missing"]], [], {}]],
    ]);
  });

  it("allows safe popover attributes with validated values while preserving zero-egress rules", () => {
    expect(drawnAttr("div", "", "popover", "auto")).toBe("auto");
    expect(drawnAttr("div", "", "popover", "manual")).toBe("manual");
    expect(drawnAttr("div", "", "popover", "")).toBe("");
    expect(drawnAttr("div", "", "popover", "evil")).toBeNull();
    expect(drawnAttr("button", "", "popovertarget", "tile-tip")).toBe("tile-tip");
    expect(drawnAttr("button", "", "popovertargetaction", "toggle")).toBe("toggle");
    expect(drawnAttr("button", "", "popovertargetaction", "navigate")).toBeNull();
  });

  it("uses higher resource budgets for extension_web while still enforcing hard caps", () => {
    // Card profile rejects > 4000 nodes; extension_web accepts 4500 nodes and still rejects past 8000.
    const cardSan = new Sanitizer();
    const batch4500 = Array.from({ length: 4500 }, (_, i) => ["t", BODY_ID, 0, [100 + i, "span", [], [], "", {}]]);
    expect(() => cardSan.clean(batch4500)).toThrow(LimitError);

    const extSan = new Sanitizer({ limits: LIMITS_EXTENSION_WEB });
    expect(() => extSan.clean(batch4500)).not.toThrow();
    const overflow = Array.from({ length: LIMITS_EXTENSION_WEB.nodesMost - 4500 + 1 }, (_, i) => [
      "t", BODY_ID, 0, [10_000 + i, "span", [], [], "", {}],
    ]);
    expect(() => extSan.clean(overflow)).toThrow(LimitError);
    expect(LIMITS_EXTENSION_WEB.htmlBytesMost).toBeGreaterThan(LIMITS_CARD.htmlBytesMost);
  });

  it("gates pointer hover & blur events behind allowHover while validating safe click/key metadata", () => {
    const known = { has: (id: number) => id === 10 || id === 20 };
    // Assistant card mode (allowHover omitted/false): hover events are rejected
    expect(guestEvent({ type: "pointerenter", target: 10 }, known)).toBeNull();
    expect(guestEvent({ type: "pointerleave", target: 10 }, known)).toBeNull();
    expect(guestEvent({ type: "blur", target: 10 }, known)).toBeNull();

    // Extension Web mode (allowHover true): hover events and safe relatedTarget/pointerType pass
    expect(guestEvent({ type: "pointerenter", target: 10, relatedTarget: 20, pointerType: "mouse" }, known, { allowHover: true })).toEqual({
      type: "pointerenter",
      target: 10,
      relatedTarget: 20,
      pointerType: "mouse",
    });
    // Unknown relatedTarget is dropped rather than trusted
    expect(guestEvent({ type: "pointerenter", target: 10, relatedTarget: 999, pointerType: "pen" }, known, { allowHover: true })).toEqual({
      type: "pointerenter",
      target: 10,
      pointerType: "pen",
    });
    expect(guestEvent({ type: "keydown", target: 10, key: "ArrowRight", code: "ArrowRight", repeat: true }, known, { allowHover: true })).toEqual({
      type: "keydown",
      target: 10,
      key: "ArrowRight",
      code: "ArrowRight",
      repeat: true,
    });
    expect(guestEvent({ type: "click", target: 10, button: 0, shiftKey: true }, known, { allowHover: true })).toEqual({
      type: "click",
      target: 10,
      button: 0,
      shiftKey: true,
    });
    expect(frameMessageFits({ n: "a", ev: { type: "pointerenter", target: 10, relatedTarget: 20, pointerType: "mouse" } })).toBe(true);
    expect(frameMessageFits({ n: "a", ev: { type: "pointerenter", target: 10, clientX: 120 } })).toBe(false);
  });
});
