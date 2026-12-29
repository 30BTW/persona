// The knowledge page's search cache keeps only the most recent queries, so typing many queries while the page stays
// open does not keep every result list for good.
import { afterEach, describe, expect, it } from "vitest";
import type { KBEntry, KBResult } from "../../lib/kb";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { SEARCHES_KEPT, forgetRecording, known, listKey, lists, remember, searches, searchKey, updateProjectCache } from "./cache";

const results = (q: string): KBResult[] => [{ entry: { kind: "docs", id: q, name: q, relevance: 0 }, count: 1 }];

afterEach(() => searches.clear());

it("releases old knowledge entries and tag lists while retaining recent reads", () => {
  for (let index = 0; index < 2048; index++) {
    const entry = results(`doc${index}`)[0].entry;
    remember([entry]);
    lists.set(`tag${index}`, { items: [entry] });
    known("docs", "doc0");
    lists.get("tag0");
  }
  expect(known("docs", "doc1")).toBeUndefined();
  expect(lists.get("tag1")).toBeUndefined();
  expect(known("docs", "doc0")?.id).toBe("doc0");
  expect(lists.get("tag2047")?.items?.[0].id).toBe("doc2047");
});

it("leaves an unusually large list to the live view and discards its stale cached version", () => {
  const row = results("example")[0].entry;
  lists.set("large", { items: [row] });
  lists.set("large", { items: Array(1025).fill(row) });
  expect(lists.get("large")).toBeUndefined();
});

describe("the knowledge search cache", () => {
  it("keeps only the most recent queries", () => {
    for (let i = 0; i < 500; i++) searches.set(`q${i}`, results(`q${i}`));
    expect(searches.size).toBe(SEARCHES_KEPT);
    expect(searches.get("q499")?.[0].entry.id).toBe("q499");
    expect(searches.get(`q${500 - SEARCHES_KEPT}`)).toBeDefined();
    expect(searches.get(`q${499 - SEARCHES_KEPT}`)).toBeUndefined();
    expect(searches.get("q0")).toBeUndefined();
  });

  it("counts a query read again as recent", () => {
    for (let i = 0; i < SEARCHES_KEPT; i++) searches.set(`q${i}`, results(`q${i}`));
    expect(searches.get("q0")).toBeDefined();
    searches.set("new", results("new"));
    expect(searches.get("q0")).toBeDefined();
    expect(searches.get("q1")).toBeUndefined();
    expect(searches.size).toBe(SEARCHES_KEPT);
  });

  it("counts a query written again as recent without growing", () => {
    for (let i = 0; i < SEARCHES_KEPT; i++) searches.set(`q${i}`, results(`q${i}`));
    searches.set("q0", results("again"));
    expect(searches.size).toBe(SEARCHES_KEPT);
    searches.set("new", results("new"));
    expect(searches.get("q0")?.[0].entry.id).toBe("again");
    expect(searches.get("q1")).toBeUndefined();
  });

  it("forgets everything on clear", () => {
    searches.set("ab", results("ab"));
    searches.clear();
    expect(searches.size).toBe(0);
    expect(searches.get("ab")).toBeUndefined();
  });
});

it("keeps explicitly captured cache keys and entries independent of the current pick", () => {
  const row = { kind: "docs", id: "scoped-note", name: "Work note", relevance: 1 };
  setRosterDefault("home");
  try {
    const workList = listKey("docs", "tag", "work");
    const workSearch = searchKey("scoped-note", "work");
    remember([row], "work");
    expect(known("docs", row.id)).toBeUndefined();
    chooseManager("work");
    expect(listKey("docs", "tag")).toBe(workList);
    expect(searchKey("scoped-note")).toBe(workSearch);
    expect(known("docs", row.id)).toBe(row);
  } finally {
    resetManagerChoice();
  }
});

it("evicts only the original assistant's project and matching search entries", () => {
  const a = { kind: "projects", id: "alpha", name: "Home Alpha", relevance: 1 };
  const b = { ...a, name: "Work Alpha" };
  const unrelated = results("alpha"); // Same ID, different kind.
  setRosterDefault("home");
  try {
    remember([a]);
    const home = { items: [a] };
    lists.set(listKey("projects"), home);
    searches.set(searchKey("same query"), [{ entry: a, count: 1 }]);
    chooseManager("work");
    remember([b]);
    lists.set(listKey("projects"), { items: [b] });
    lists.set(listKey("projects", "ops"), { items: [b], tags: ["ops"] });
    const docs = { items: [unrelated[0].entry] };
    lists.set(listKey("docs"), docs);
    searches.set(searchKey("same query"), [{ entry: b, count: 1 }]);
    searches.set(searchKey("unrelated"), unrelated);

    chooseManager(null);
    updateProjectCache("work", "alpha");
    expect(lists.get(listKey("projects"))).toBe(home);
    expect(known("projects", "alpha")).toBe(a);
    expect(searches.get(searchKey("same query"))).toEqual([{ entry: a, count: 1 }]);

    setRosterDefault("work");
    expect(lists.get(listKey("projects"))?.items).toEqual([]);
    expect(lists.get(listKey("projects", "ops"))).toEqual({ items: [], tags: ["ops"] });
    expect(known("projects", "alpha")).toBeUndefined();
    expect(searches.get(searchKey("same query"))).toBeUndefined();
    expect(searches.get(searchKey("unrelated"))).toBe(unrelated);

    searches.set(searchKey("while deleted"), []);
    updateProjectCache("work");
    expect(searches.get(searchKey("while deleted"))).toBeUndefined();
    expect(lists.get(listKey("projects"))).toBeUndefined();
    expect(lists.get(listKey("projects", "ops"))).toBeUndefined();
    expect(lists.get(listKey("docs"))).toBe(docs);
    expect(searches.get(searchKey("unrelated"))).toBeUndefined();
    chooseManager("home");
    expect(lists.get(listKey("projects"))).toBe(home);
  } finally {
    lists.clear();
    resetManagerChoice();
  }
});

describe("forgetRecording", () => {
  afterEach(() => {
    lists.clear();
    searches.clear();
  });

  it("removes a deleted recording from entries, meetings/recordings lists and scoped searches while keeping any merged imported meeting", () => {
    const imported: KBEntry = { kind: "meetings", id: "imp-1", name: "Weekly sync", relevance: 1 };
    const merged: KBEntry = { kind: "recordings", id: "rec-1", name: "Weekly sync", relevance: 1, imported };
    const other: KBEntry = { kind: "recordings", id: "rec-2", name: "Other call", relevance: 1 };
    remember([merged, other]);
    lists.set(listKey("meetings"), { items: [merged, other] });
    lists.set(listKey("meetings", "ops"), { items: [merged] });
    lists.set(listKey("recordings"), { items: [merged, other] });
    searches.set(searchKey("weekly"), [{ entry: merged, count: 1 }]);
    searches.set("other-manager|weekly", [{ entry: other, count: 1 }]);

    forgetRecording("REC-1", "");

    expect(known("recordings", "rec-1")).toBeUndefined();
    expect(known("recordings", "rec-2")?.id).toBe("rec-2");
    expect(lists.get(listKey("meetings"))?.items?.map((x) => `${x.kind}/${x.id}`)).toEqual(["meetings/imp-1", "recordings/rec-2"]);
    expect(lists.get(listKey("meetings", "ops"))?.items?.map((x) => `${x.kind}/${x.id}`)).toEqual(["meetings/imp-1"]);
    expect(lists.get(listKey("recordings"))?.items?.map((x) => `${x.kind}/${x.id}`)).toEqual(["recordings/rec-2"]);
    expect(searches.get(searchKey("weekly"))).toBeUndefined();
    expect(searches.get("other-manager|weekly")).toBeDefined();
  });

  it("keeps invalidation on the original scope even after the roster default changes", () => {
    const recA: KBEntry = { kind: "recordings", id: "rec-1", name: "Home call", relevance: 1 };
    const recB: KBEntry = { kind: "recordings", id: "rec-1", name: "Work call", relevance: 1 };
    const legacy: KBEntry = { kind: "recordings", id: "rec-1", name: "Legacy call", relevance: 1 };
    try {
      remember([legacy], "");
      lists.set(listKey("meetings", undefined, ""), { items: [legacy] });
      searches.set(searchKey("call", ""), [{ entry: legacy, count: 1 }]);

      setRosterDefault("home");
      remember([recA]);
      lists.set(listKey("meetings"), { items: [recA] });
      lists.set(listKey("recordings"), { items: [recA] });
      searches.set(searchKey("call"), [{ entry: recA, count: 1 }]);

      setRosterDefault("work");
      remember([recB]);
      lists.set(listKey("meetings"), { items: [recB] });
      lists.set(listKey("recordings"), { items: [recB] });
      searches.set(searchKey("call"), [{ entry: recB, count: 1 }]);

      forgetRecording("REC-1", "home");
      expect(known("recordings", "rec-1")).toEqual(recB);
      expect(lists.get(listKey("meetings"))?.items).toEqual([recB]);
      expect(lists.get(listKey("recordings"))?.items).toEqual([recB]);
      expect(searches.get(searchKey("call"))).toEqual([{ entry: recB, count: 1 }]);

      forgetRecording("REC-1", "");
      expect(known("recordings", "rec-1")).toEqual(recB);
      expect(lists.get(listKey("meetings"))?.items).toEqual([recB]);
      expect(searches.get(searchKey("call"))).toEqual([{ entry: recB, count: 1 }]);
      expect(lists.get(listKey("meetings", undefined, ""))?.items).toEqual([]);
      expect(searches.get(searchKey("call", ""))).toBeUndefined();

      chooseManager("home");
      expect(known("recordings", "rec-1")).toBeUndefined();
      expect(lists.get(listKey("meetings"))?.items).toEqual([]);
      expect(lists.get(listKey("recordings"))?.items).toEqual([]);
      expect(searches.get(searchKey("call"))).toBeUndefined();
    } finally {
      resetManagerChoice();
    }
  });
});
