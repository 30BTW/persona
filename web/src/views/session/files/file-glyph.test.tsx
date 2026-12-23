// @vitest-environment jsdom
// The table of file icons is not in the first screen's code (#39882): until it is in, a file has the plain file icon at
// the same size, and then its own, without the page being drawn again.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";

afterEach(() => {
  vi.doUnmock("./file-kinds");
  vi.unstubAllGlobals();
});

it("draws the plain file icon until the table is in, at the same size, and a folder at once", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.resetModules();
  const kinds = await vi.importActual<typeof import("./file-kinds")>("./file-kinds");
  let arrive = () => {};
  const arrival = new Promise<void>((resolve) => (arrive = resolve));
  vi.doMock("./file-kinds", async () => {
    await arrival;
    return kinds;
  });
  const { FileGlyph, fileKinds } = await import("./file-glyph");
  await (await import("../../../ui/icon-library/Icon")).loadLaterIcons();
  const host = document.createElement("div");
  const root = createRoot(host);
  const icons = () => [...host.querySelectorAll("svg")].map((svg) => ({ frame: [svg.getAttribute("width"), svg.getAttribute("height"), svg.getAttribute("class")], drawing: svg.innerHTML }));
  await act(async () => root.render(<><FileGlyph name="Makefile" /><FileGlyph name="photo.png" inline /><FileGlyph name="notes.md" size={14} /><FileGlyph name="src" dir size={14} /></>));
  const [plain, photo, notes, folder] = icons();
  expect(plain!.drawing).not.toBe("");
  expect([photo!.drawing, notes!.drawing]).toEqual([plain!.drawing, plain!.drawing]);
  expect(folder!.drawing).not.toBe(plain!.drawing);
  await act(async () => {
    arrive();
    await fileKinds.load();
  });
  const after = icons();
  expect(after.map((icon) => icon.frame)).toEqual([plain, photo, notes, folder].map((icon) => icon!.frame));
  expect(after[0]).toEqual(plain);
  expect(after[3]).toEqual(folder);
  for (const icon of after.slice(1, 3)) expect(["", plain!.drawing]).not.toContain(icon.drawing);
  act(() => root.unmount());
});
