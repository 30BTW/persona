// @vitest-environment jsdom
// Settings › Labs "topics inside topics": off by default, kept in this browser only, updates checked.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { parseDocument, type ConfigurationDocument } from "./configuration/contract";
import { KB_TOPIC_TREE_KEY, kbTopicTree } from "./labs-kb-topic-tree-store";
import { kbTopicTreeLabsSource } from "./labs-kb-topic-tree";

const source = kbTopicTreeLabsSource();
const read = async () => (await source.read()) as ConfigurationDocument;
beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
});
afterEach(() => localStorage.clear());

describe("the topic tree lab", () => {
  it("is a valid toggle document, off by default, scoped to this browser", async () => {
    const doc = await read();
    expect(parseDocument(doc).writable).toBe(true);
    expect(doc.groups[0].fields[0]).toMatchObject({ id: "topic_tree", kind: "toggle", default: false });
    expect(doc.groups[0].fields[0].read_only).toBeUndefined();
    expect(doc.values).toEqual({ topic_tree: false });
    expect(JSON.stringify(doc)).toContain("This browser only");
    expect(kbTopicTree()).toBe(false);
  });

  it("turns on and off, storing nothing when off", async () => {
    const doc = await read();
    const on = (await source.update({ schema_version: 1, id: doc.id, revision: doc.revision, changes: { topic_tree: true } })) as ConfigurationDocument;
    expect(kbTopicTree()).toBe(true);
    expect(localStorage.getItem(KB_TOPIC_TREE_KEY)).toBe("1");
    const off = (await source.update({ schema_version: 1, id: on.id, revision: on.revision, reset: ["topic_tree"] })) as ConfigurationDocument;
    expect(off.values).toEqual({ topic_tree: false });
    expect(localStorage.getItem(KB_TOPIC_TREE_KEY)).toBeNull();
  });
});
