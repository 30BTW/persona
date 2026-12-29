import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { EntryPreferences, type SavedEntries } from "../src/entry-preferences.js";
import { JSONStore } from "../src/store.js";
import { loadStrings } from "../src/strings.js";
import { seeded } from "./seeded.js";

test("only explicit booleans enable local shortcuts, independently of the existing island choice", async () => {
  const store = { update: async () => assert.fail("reading preferences must not write defaults") };
  for (const saved of [undefined, { island: false }, { trayCall: 1, trayMeeting: "true", fileMenu: {}, locateInSidebar: [], island: "on" }]) {
    const entries = new EntryPreferences("darwin", store, saved);
    assert.deepEqual(entries.settings().map(s => [s.key, s.enabled]), [
      ["trayCall", false], ["trayMeeting", false], ["locateInSidebar", false], ["fileMenu", false],
    ]);
    assert.equal(entries.enabled("island"), false);
  }
  const entries = new EntryPreferences("darwin", store, { island: true });
  assert.equal(entries.enabled("island"), true);
  assert.ok(entries.settings().every(s => !s.enabled));
  for (const locale of ["en", "zh-Hans", "ja"] as const) {
    const words = await loadStrings(join(import.meta.dirname, "../../src/locales"), locale);
    for (const { title, hint } of entries.settings()) assert.ok(words[title] && words[hint], locale);
    assert.ok(words.shortcut_save_failed);
  }
});

test("shortcut and island changes survive restart and leave older and unknown fields intact", async t => {
  const dir = await mkdtemp(join(tmpdir(), "desktop-entries-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const store = JSONStore.inUserData(dir);
  const old = { hub: "https://example.com/", zoomFactor: 1.25, island: true, future: { keep: true } };
  await store.update(old);
  const restart = async () => new EntryPreferences("darwin", store, await store.read<SavedEntries>());
  const entries = await restart();
  await Promise.all([entries.setShortcut("trayMeeting", true), entries.setShortcut("fileMenu", true)]);
  const restored = await restart();
  assert.deepEqual(restored.settings().filter(s => s.enabled).map(s => s.key), ["trayMeeting", "fileMenu"]);
  assert.equal(restored.enabled("island"), true);
  await restored.setShortcut("fileMenu", false);
  await restored.setIsland(false);
  assert.equal((await restart()).enabled("fileMenu"), false);
  assert.deepEqual(await store.read(), { ...old, trayMeeting: true, fileMenu: false, island: false });
});

test("unsupported and unknown entries cannot be enabled and a failed save leaves the menu unchanged", async t => {
  const update = t.mock.fn(async () => { throw new Error("write failed"); });
  const entries = new EntryPreferences("win32", { update }, { fileMenu: true, locateInSidebar: true, island: true, trayMeeting: true });
  assert.deepEqual(entries.settings().map(s => s.key), ["trayCall", "trayMeeting"]);
  for (const key of ["fileMenu", "locateInSidebar", "island"] as const) {
    assert.equal(entries.enabled(key), false);
    await assert.rejects(entries.setShortcut(key, true), TypeError);
  }
  await assert.rejects(entries.setShortcut("hub", true), TypeError);
  await assert.rejects(entries.setShortcut("trayCall", "true"), TypeError);
  assert.equal(update.mock.callCount(), 0);
  await assert.rejects(entries.setShortcut("trayMeeting", false), /write failed/);
  assert.equal(entries.enabled("trayMeeting"), true);
});

test("concurrent toggles on the same key serialize writes, recover from failures, and never clobber newer committed state", async () => {
  const disk: Record<string, unknown> = {};
  const inFlight = new Map<string, number>();
  const maxConcurrent = new Map<string, number>();
  const pending: Array<{ patch: Record<string, unknown>; resolve: () => void; reject: (err: Error) => void }> = [];

  const store = {
    update(patch: Record<string, unknown>): Promise<void> {
      const [key] = Object.keys(patch);
      assert.ok(key);
      const count = (inFlight.get(key) ?? 0) + 1;
      inFlight.set(key, count);
      maxConcurrent.set(key, Math.max(maxConcurrent.get(key) ?? 0, count));
      return new Promise<void>((resolve, reject) => {
        pending.push({
          patch,
          resolve: () => {
            inFlight.set(key, (inFlight.get(key) ?? 1) - 1);
            Object.assign(disk, patch);
            resolve();
          },
          reject: err => {
            inFlight.set(key, (inFlight.get(key) ?? 1) - 1);
            reject(err);
          },
        });
      });
    },
  };

  const entries = new EntryPreferences("darwin", store);
  const drainMicrotasks = () => new Promise<void>(resolve => setImmediate(resolve));
  const first = entries.setShortcut("trayCall", true);
  const second = entries.setShortcut("trayCall", false);
  const islandFirst = entries.setIsland(true);
  const islandSecond = entries.setIsland(false);
  await drainMicrotasks();

  // Only one write per key may enter store.update concurrently.
  assert.equal(maxConcurrent.get("trayCall"), 1, "same-key shortcut writes must serialize");
  assert.equal(maxConcurrent.get("island"), 1, "same-key island writes must serialize");
  assert.equal(pending.length, 2, "distinct keys may proceed independently while same-key writes queue");

  // Fail the first trayCall write; the queued second write must still execute and commit false.
  const firstTray = pending.find(p => "trayCall" in p.patch)!;
  pending.splice(pending.indexOf(firstTray), 1);
  firstTray.reject(new Error("transient io"));
  await assert.rejects(first, /transient io/);
  await drainMicrotasks();
  assert.equal(entries.enabled("trayCall"), false);

  while (pending.length > 0) {
    pending.shift()!.resolve();
    await drainMicrotasks();
  }
  await Promise.all([second, islandFirst, islandSecond]);
  assert.equal(entries.enabled("trayCall"), false);
  assert.equal(disk.trayCall, false);
  assert.equal(entries.enabled("island"), false);
  assert.equal(disk.island, false);
  assert.equal(maxConcurrent.get("trayCall"), 1);
  assert.equal(maxConcurrent.get("island"), 1);

  // 50-seed randomized interleavings across shortcut and island toggles with random write failures.
  const shortcuts = ["trayCall", "trayMeeting", "fileMenu", "locateInSidebar"] as const;
  for (let seed = 1; seed <= 50; seed++) {
    const next = seeded(seed);
    const seedDisk: Record<string, boolean> = {};
    const seedActive = new Map<string, number>();
    const queue: Array<{ key: string; value: boolean; settle: (ok: boolean) => void }> = [];
    const seededEntries = new EntryPreferences("darwin", {
      update(patch: Record<string, unknown>) {
        const [key, value] = Object.entries(patch)[0]!;
        const c = (seedActive.get(key) ?? 0) + 1;
        seedActive.set(key, c);
        assert.equal(c, 1, `seed=${seed} key=${key}: concurrent writes exceeded 1`);
        return new Promise<void>((resolve, reject) => {
          queue.push({
            key,
            value: Boolean(value),
            settle: ok => {
              seedActive.set(key, (seedActive.get(key) ?? 1) - 1);
              if (ok) {
                seedDisk[key] = Boolean(value);
                resolve();
              } else {
                reject(new Error("disk error"));
              }
            },
          });
        });
      },
    });
    const promises: Promise<unknown>[] = [];
    for (let step = 0; step < 24; step++) {
      if (queue.length > 0 && next(3) === 0) {
        const idx = next(queue.length);
        const [item] = queue.splice(idx, 1);
        item!.settle(next(4) !== 0);
        await drainMicrotasks();
      } else if (next(5) === 0) {
        promises.push(seededEntries.setIsland(next(2) === 0).catch(() => {}));
        await drainMicrotasks();
      } else {
        const key = shortcuts[next(shortcuts.length)]!;
        promises.push(seededEntries.setShortcut(key, next(2) === 0).catch(() => {}));
        await drainMicrotasks();
      }
    }
    while (queue.length > 0) {
      queue.shift()!.settle(next(4) !== 0);
      await drainMicrotasks();
    }
    await Promise.all(promises);
    for (const key of [...shortcuts, "island"] as const) {
      assert.equal(seededEntries.enabled(key), Boolean(seedDisk[key]), `seed=${seed} key=${key}: memory diverged from disk`);
    }
  }
});
