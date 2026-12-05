// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { imageURL } from "../../lib/api";
import { loadPages } from "../../lib/lazy-page";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Item, Machine, Session } from "../../lib/types";
import { MessagePictures, Thumb } from "./Steps";
import { TurnImages } from "./TurnImages";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const machine = { id: "main", name: "Main", online: true };
const item: Item = { id: "one#1", seq: 1, role: "user", kind: "image", image: { mime: "image/jpeg", lazy: true, version: "image-version" } };
const renderers = {
  MessagePictures: (picture: Item) => <MessagePictures items={[picture]} mid="main" sid="chat" />,
  Thumb: (picture: Item) => <Thumb item={picture} mid="main" sid="chat" />,
  TurnImages: (picture: Item) => <TurnImages images={[{ key: picture.id, item: picture, label: "Screenshot", source: "screenshot" }]} mid="main" sid="chat" />,
};

function machineInventory(machines: Machine[]) {
  const chat = { machine_id: "main", session_id: "chat", title: "Chat", status: "idle", state: "idle" } as Session;
  act(() => applyCompleteSessions([chat], [], { machines, loaded: true }));
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  reset();
  await loadPages();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

const sources = () => Array.from(document.images, (image) => image.getAttribute("src"));

describe.each(Object.entries(renderers))("%s", (_name, render) => {
  it("uses the preview until the viewer opens the original", () => {
    act(() => root.render(render(item)));
    // Cached transcript items can be drawn before capabilities arrive.
    expect(sources().filter(Boolean)).toEqual([]);
    machineInventory([{ ...machine, session_image_preview: true }]);
    const original = imageURL("main", "chat", item.id);
    const preview = `${original}&preview=800&v=image-version`;
    expect(sources()).toEqual([preview]);
    expect(document.querySelector('[role="dialog"]')).toBeNull();

    act(() => host.querySelector("button")!.click());
    expect(document.querySelector('[role="dialog"] img')?.getAttribute("src")).toBe(original);
    expect(sources()).toEqual([preview, original]);
  });

  it("uses the original URL on an older node", () => {
    machineInventory([machine]);
    act(() => root.render(render(item)));
    expect(sources()).toEqual([imageURL("main", "chat", item.id)]);
  });
});

it("uses the physical node's capability on a logical session URL", () => {
  const source = { id: "source", name: "Source", online: true };
  const projected: Item = { ...item, id: "segment:second:one#1", image: { ...item.image!, source_machine: source.id } };
  const original = imageURL("main", "chat", projected.id);
  machineInventory([{ ...machine, session_image_preview: true }, source]);
  act(() => root.render(renderers.MessagePictures(projected)));
  expect(sources()).toEqual([original]);

  machineInventory([machine, { ...source, session_image_preview: true }]);
  expect(sources()).toEqual([`${original}&preview=800&v=image-version`]);

  machineInventory([machine, { ...source, session_image_preview: true, online: false }]);
  expect(sources()).toEqual([original]);
});
