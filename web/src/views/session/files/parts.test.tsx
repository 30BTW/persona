// The empty state every page shares (Empty): its line under the title wraps between words, so an English sentence is
// never cut inside a word ("make sure t / he hub", web usability audit item 86); only a string too long for a line of
// its own (a path, an id) may break inside it. Chrome's line breaking itself is checked by web/e2e/shell-connection.mjs.
import { beforeAll, describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { fileKinds } from "./file-glyph";
import { Empty, FileGlyph } from "./parts";

describe("Empty", () => {
  it("wraps its detail between words and breaks only an unbroken string that can't fit", () => {
    const html = renderToStaticMarkup(<Empty icon="hub" title="Offline" detail="Can't reach the hub. Check your network, or make sure the hub machine is on." />);
    const detail = /<div class="([^"]*)">Can&#x27;t reach the hub/.exec(html)?.[1].split(" ") ?? [];
    expect(detail).toContain("[overflow-wrap:anywhere]");
    expect(detail).not.toContain("break-all");
    expect(detail).not.toContain("break-words");
  });
});

describe("FileGlyph", () => {
  beforeAll(() => fileKinds.load());

  it("renders restrained neutral text-ink-3 glyphs for both folders and files", () => {
    const folder = renderToStaticMarkup(<FileGlyph name="src" dir size={14} />);
    expect(folder).toContain("text-ink-3");
    expect(folder).not.toContain("text-accent");

    const file = renderToStaticMarkup(<FileGlyph name="app.ts" size={14} />);
    expect(file).toContain("text-ink-3");
    expect(file).not.toContain("text-accent");
  });

  it("draws the same glyph in the same color in a link and in a listing", () => {
    const drawn = (html: string) => [/style="([^"]*)"/.exec(html)?.[1] ?? "", html.slice(html.indexOf(">") + 1)];
    for (const name of ["README.md", "paper.pdf", "table.csv", "clip.mp4", "backup.zip", "app.ts", "Makefile"]) {
      const [link, listing] = [renderToStaticMarkup(<FileGlyph name={name} inline />), renderToStaticMarkup(<FileGlyph name={name} />)];
      expect(link).toContain('aria-hidden="true"');
      expect(link).toContain('class="path-link-glyph"');
      expect(drawn(link)[1], name).toContain("<path");
      expect(drawn(link), name).toEqual(drawn(listing));
    }
    expect(renderToStaticMarkup(<FileGlyph name="folder.py" dir inline />)).toBe(renderToStaticMarkup(<FileGlyph name="folder" dir inline />));
  });

  it("colors a kind of file and leaves the others the color of their place", () => {
    expect(renderToStaticMarkup(<FileGlyph name="paper.pdf" />)).toContain("--hue-red");
    for (const name of ["app.ts", "backup.zip", "Makefile"]) expect(renderToStaticMarkup(<FileGlyph name={name} />), name).not.toContain("style=");
  });
});
