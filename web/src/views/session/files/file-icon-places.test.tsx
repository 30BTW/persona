// @vitest-environment jsdom
// Every place that names a file draws that file's own icon (file-kinds.ts), so the same file looks the same in a sent
// card, an @ reference, a changed file and the files panel (#39885).
import type { ReactNode } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { beforeAll, expect, it } from "vitest";
import type { ContextRef } from "../../../lib/links";
import { AttachmentTray } from "../../../ui/AttachmentTray";
import { TurnChangesFileFace } from "../../chat/ChatVisualAtoms";
import { FileCards } from "../../chat/FileCards";
import { ReferenceIcon } from "../../chat/reference-icon";
import { TurnChanges } from "../../chat/TurnChanges";
import { ContextChipList } from "../../link/ContextChipList";
import { ReviewFileTree } from "../ReviewFileTree";
import { FileGlyph, fileKinds } from "./file-glyph";

beforeAll(() => fileKinds.load());

/** The first icon a view draws: its drawing and its color. */
function icon(view: ReactNode) {
  const host = document.createElement("div");
  host.innerHTML = renderToStaticMarkup(view);
  const svg = host.querySelector("svg")!;
  return { drawing: svg.innerHTML, color: /--hue-([a-z]+)/.exec(svg.getAttribute("style") ?? "")?.[1] };
}
const own = (name: string, dir?: boolean) => icon(<FileGlyph name={name} dir={dir} />);
const file = (path: string, title = path): ContextRef => ({ id: "1", kind: "file", title, url: "", text: path, attrs: { path } });
const name = (path: string) => path.split("/").filter(Boolean).pop()!;

const places: [string, (path: string) => ReactNode][] = [
  ["a file card", (path) => <FileCards mid="m" files={[{ kind: "file", path, name: name(path), size: 10 }]} />],
  ["an attachment", (path) => <AttachmentTray attachments={[{ id: "1", name: name(path) }]} onRemove={() => {}} />],
  ["an @ reference in the words", (path) => <ReferenceIcon of={file(path, name(path))} />],
  ["a quoted file's chip", (path) => <ContextChipList refs={[file(path, name(path))]} onRemove={() => {}} />],
  ["a changed file in the chat", (path) => <TurnChanges mid="m" sid="s" changes={{ files: [{ path, shown: name(path), add: 1, del: 0, exact: true }], add: 1, del: 0, exact: true }} />],
  ["a changed file in the settings preview", (path) => <TurnChangesFileFace shown={path} />],
  ["a changed file in the review panel", (path) => <ReviewFileTree files={[{ path: name(path), status: "modified", added: 1, deleted: 0 }]} query="" onQueryChange={() => {}} viewed={() => false} onSelect={() => {}} onToggleViewed={() => {}} />],
];

it.each(places)("%s has the file's own icon", (place, view) => {
  for (const path of ["/w/paper.pdf", "/w/复习 提纲.md", "/w/clip.mp4", "/w/app.ts", "/w/invite.ics"]) {
    const markup = renderToStaticMarkup(<>{view(path)}</>);
    const host = document.createElement("div");
    host.innerHTML = markup;
    const drawings = [...host.querySelectorAll("svg")].map((svg) => svg.innerHTML);
    expect(drawings, `${place}: ${path}`).toContain(own(path).drawing);
    if (own(path).color) expect(markup, `${place}: ${path}`).toContain(`--hue-${own(path).color}`);
  }
});

it("draws a folder for an @ folder, whatever its name", () => {
  for (const path of ["src/", "docs.v2/"]) {
    expect(icon(<ReferenceIcon of={file(path)} />)).toEqual(own(path, true));
    expect(icon(<ContextChipList refs={[file(path)]} onRemove={() => {}} />)).toEqual(own(path, true));
  }
});

it("draws a picture for a file known to be one without a picture's name", () => {
  expect(icon(<FileCards mid="m" files={[{ kind: "image", path: "/w/IMG_0001", name: "IMG_0001" }]} />)).toEqual(own("a.png"));
});

it("quiets the icon of a deleted or viewed file with its name", () => {
  const tree = (status: "deleted" | "modified", seen: boolean) => renderToStaticMarkup(<ReviewFileTree files={[{ path: "paper.pdf", status, added: 1, deleted: 0 }]} query="" onQueryChange={() => {}} viewed={() => seen} onSelect={() => {}} onToggleViewed={() => {}} />);
  expect(tree("modified", false)).toContain("--hue-red");
  expect(tree("deleted", false)).not.toContain("--hue-red");
  expect(tree("modified", true)).not.toContain("--hue-red");
});
