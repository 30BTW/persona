// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { bindOriginalImageItems, dedupeAttachedPhotoPaths, parseAttachedImageOriginals, parseOriginalImageLines } from "./original-image-notes";
import { parseUserText } from "./turns";
import type { Item } from "./types";

describe("preserved original chat images parsing and deduplication", () => {
  it("strips original[N]:<path> from visible text and extracts indexed paths without creating duplicate photos", () => {
    const raw = "Inspect this screenshot\n\n<attached_images>\noriginal[0]:/home/demo/.persona/uploads/2026-12-27/Screenshot 1.png\noriginal[2]:~/Pictures/full.png\n</attached_images>";
    const parsed = parseUserText(raw);
    expect(parsed.text).toBe("Inspect this screenshot");
    expect(parsed.photos).toEqual([]);
    expect(parseOriginalImageLines(raw)).toEqual({
      0: "/home/demo/.persona/uploads/2026-12-27/Screenshot 1.png",
      2: "~/Pictures/full.png",
    });
  });

  it("parses mixed Codex local_image bare paths and original[N]: lines from one <attached_images> block", () => {
    const raw = "Compare\n\n<attached_images>\n/home/demo/.persona/uploads/2026-12-27/model.jpg\noriginal[0]:/home/demo/.persona/uploads/2026-12-27/full.png\n</attached_images>";
    const parsed = parseUserText(raw);
    expect(parsed.text).toBe("Compare");
    expect(parsed.photos).toEqual(["/home/demo/.persona/uploads/2026-12-27/model.jpg"]);
    expect(parseOriginalImageLines(raw)).toEqual({ 0: "/home/demo/.persona/uploads/2026-12-27/full.png" });
  });

  it("parses Windows drive and UNC absolute original paths while rejecting relative paths and control characters", () => {
    const raw = [
      "Windows capture",
      "",
      "<attached_images>",
      String.raw`original[0]:C:\Users\demo\.persona\uploads\2026-12-27\Screenshot 1.png`,
      "original[1]:d:/Users/demo/.persona/uploads/2026-12-27/forward.png",
      String.raw`original[2]:\\fileserver\uploads\2026-12-27\unc.png`,
      "original[3]://fileserver/uploads/2026-12-27/forward-unc.png",
      "original[4]:relative/path.png",
      "original[5]:C:relative.png",
      "original[6]:",
      String.raw`original[7]:\\server-only`,
      String.raw`original[8]:\\`,
      "original[9]:/home/demo/bad\x00ctrl.png",
      String.raw`original[10]:C:\Users\demo\bad` + "\x07bell.png",
      "original[11]:/home/demo/bad\x7fdel.png",
      "original[12]:/home/demo/bad\ttab.png",
      "original[-1]:/home/demo/neg.png",
      "</attached_images>",
    ].join("\n");

    const parsed = parseUserText(raw);
    expect(parsed.text).toBe("Windows capture");
    expect(parsed.photos).toEqual([]);
    expect(parseOriginalImageLines(raw)).toEqual({
      0: String.raw`C:\Users\demo\.persona\uploads\2026-12-27\Screenshot 1.png`,
      1: "d:/Users/demo/.persona/uploads/2026-12-27/forward.png",
      2: String.raw`\\fileserver\uploads\2026-12-27\unc.png`,
      3: "//fileserver/uploads/2026-12-27/forward-unc.png",
    });

    const items: Item[] = [
      {
        id: "w1#0",
        seq: 1,
        role: "user",
        kind: "image",
        image: { mime: "image/jpeg", data: "AAAA" },
      },
      {
        id: "w1#1",
        seq: 1,
        role: "user",
        kind: "image",
        image: { mime: "image/jpeg", data: "BBBB" },
      },
      {
        id: "w1#2",
        seq: 1,
        role: "user",
        kind: "image",
        image: { mime: "image/jpeg", data: "CCCC" },
      },
      {
        id: "w1#3",
        seq: 1,
        role: "user",
        kind: "text",
        text: raw,
      },
    ];
    const bound = bindOriginalImageItems(items);
    expect(bound.map((it) => it.image?.original_path)).toEqual([
      String.raw`C:\Users\demo\.persona\uploads\2026-12-27\Screenshot 1.png`,
      "d:/Users/demo/.persona/uploads/2026-12-27/forward.png",
      String.raw`\\fileserver\uploads\2026-12-27\unc.png`,
    ]);
  });

  it("binds original_path onto inline user image items as a fallback and prevents duplicate AttachedPhotos rendering", () => {
    const items: Item[] = [
      {
        id: "u1#0",
        seq: 1,
        role: "user",
        kind: "image",
        image: { mime: "image/jpeg", data: "AAAA" },
      },
      {
        id: "u1#1",
        seq: 1,
        role: "user",
        kind: "text",
        text: "Look closely\n\n<attached_images>\n/home/demo/.persona/uploads/2026-12-27/full.png\noriginal[0]:/home/demo/.persona/uploads/2026-12-27/full.png\n</attached_images>",
      },
      {
        id: "t1#0",
        seq: 2,
        role: "user",
        kind: "image",
        tool_use_id: "tool-1",
        image: { mime: "image/png", data: "BBBB" },
      },
    ];

    const originals = parseAttachedImageOriginals(items);
    expect(originals).toEqual({ 0: "/home/demo/.persona/uploads/2026-12-27/full.png" });

    // Same path is not rendered a second time via AttachedPhotos.
    const visiblePhotos = dedupeAttachedPhotoPaths(["/home/demo/.persona/uploads/2026-12-27/full.png"], items, originals);
    expect(visiblePhotos).toEqual([]);

    const bound = bindOriginalImageItems(items);
    expect(bound).toHaveLength(2);
    expect(bound[0].image?.original_path).toBe("/home/demo/.persona/uploads/2026-12-27/full.png");
    expect(bound[1].image?.original_path).toBeUndefined();
    // Input item is never mutated in place.
    expect(items[0].image?.original_path).toBeUndefined();
  });
});
