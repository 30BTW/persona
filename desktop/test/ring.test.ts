import { test } from "node:test";
import assert from "node:assert/strict";
import { DesktopRinger, parseRing } from "../src/ring.js";
import type { RingDeps } from "../src/ring.js";

// A call ringing in the page rings the app (#21403): a notification with Answer and Decline, attention (the Dock or
// the taskbar) and the window in front without the keyboard; Answer and a click give it the keyboard, Decline does not;
// the ring stops when the page says so, when the person acts, or when the page goes.

function harness() {
  const log: string[] = [];
  let on: { action: (index: number) => void; click: () => void } | undefined;
  const deps: RingDeps = {
    notify: (n, handlers) => { log.push(`notify ${n.title} | ${n.body} | ${n.buttons.join("/")}`); on = handlers; return { close: () => void log.push("close") }; },
    attention: () => { log.push("attention"); return () => void log.push("attention off"); },
    showInactive: () => void log.push("show inactive"),
    focus: () => void log.push("focus"),
    send: (id, action) => void log.push(`send ${id} ${action}`),
  };
  return { ringer: new DesktopRinger(deps), log, on: () => on! };
}

const ring = { id: "call_ring", title: "Urgent call", body: "Cloud bill running away", answer: "Answer", decline: "Decline" };

test("what the page sends is kept to the bridge's shape", () => {
  assert.deepEqual(parseRing({ ...ring, extra: 1, body: "  two\n lines " }), { ...ring, body: "two lines" });
  assert.equal(parseRing({ ...ring, id: "../x" }), undefined);
  assert.equal(parseRing({ ...ring, answer: "" }), undefined);
  assert.equal(parseRing("ring"), undefined);

  // Truncation must not split surrogate pairs at field boundaries.
  const emojiRing = parseRing({
    ...ring,
    title: `${"t".repeat(199)}📞extra`,
    body: `${"b".repeat(499)}🔔extra`,
    answer: `${"a".repeat(39)}✅extra`,
    decline: `${"d".repeat(39)}🚫extra`,
  });
  assert.equal(emojiRing?.title, `${"t".repeat(199)}📞`);
  assert.equal(emojiRing?.body, `${"b".repeat(499)}🔔`);
  assert.equal(emojiRing?.answer, `${"a".repeat(39)}✅`);
  assert.equal(emojiRing?.decline, `${"d".repeat(39)}🚫`);
});

test("a ring shows the notification, asks for attention and shows the window without the keyboard", () => {
  const h = harness();
  h.ringer.ring(ring);
  assert.deepEqual(h.log, ["notify Urgent call | Cloud bill running away | Answer/Decline", "attention", "show inactive"]);
  assert.equal(h.ringer.size, 1);
  h.ringer.stop("call_ring");
  assert.deepEqual(h.log.slice(3), ["close", "attention off"]);
  assert.equal(h.ringer.size, 0);
  h.ringer.stop("call_ring"); // already stopped: nothing
  assert.equal(h.log.length, 5);
});

test("Answer and a click give the window the keyboard and tell the page; Decline only tells it", () => {
  for (const [act, want] of [[(o: { action: (i: number) => void }) => o.action(0), ["focus", "send call_ring answer"]], [(o: { action: (i: number) => void }) => o.action(1), ["send call_ring decline"]], [(o: { click: () => void }) => o.click(), ["focus", "send call_ring open"]]] as const) {
    const h = harness();
    h.ringer.ring(ring);
    act(h.on() as never);
    assert.deepEqual(h.log.slice(3), ["close", "attention off", ...want]);
    assert.equal(h.ringer.size, 0);
  }
});

test("the same call ringing again replaces its ring, and the page going stops them all", () => {
  const h = harness();
  h.ringer.ring(ring);
  h.ringer.ring(ring);
  h.ringer.ring({ ...ring, id: "call_other" });
  assert.equal(h.ringer.size, 2);
  assert.equal(h.log.filter((l) => l === "close").length, 1);
  h.ringer.stopAll();
  assert.equal(h.ringer.size, 0);
  assert.equal(h.log.filter((l) => l === "attention off").length, 3);
});

test("the island's Answer and Decline act as the notification's, and every change of the rings is told (#21418)", () => {
  const log: string[] = [];
  let told: string[][] = [];
  const deps: RingDeps = {
    notify: () => ({ close: () => void log.push("close") }),
    attention: () => () => void log.push("attention off"),
    showInactive: () => {},
    focus: () => void log.push("focus"),
    send: (id, action) => void log.push(`send ${id} ${action}`),
  };
  const ringer = new DesktopRinger(deps, rings => void told.push(rings.map(r => r.id)));
  ringer.ring(ring);
  ringer.ring({ ...ring, id: "call_two" });
  assert.deepEqual(told, [["call_ring"], ["call_ring", "call_two"]]);
  assert.deepEqual(ringer.now().map(r => r.id), ["call_ring", "call_two"]);
  told = [];
  ringer.act("call_two", "answer");
  assert.deepEqual(log, ["close", "attention off", "focus", "send call_two answer"]);
  assert.deepEqual(told, [["call_ring"]]);
  ringer.act("call_gone", "decline"); // not ringing: nothing
  assert.equal(log.length, 4);
});

test("stale and duplicate notification callbacks after stop, action, or replacement are ignored", () => {
  // 1. Late notification callback after stop() or stopAll() does not focus or send.
  const h1 = harness();
  h1.ringer.ring(ring);
  const firstOn = h1.on();
  h1.ringer.stop("call_ring");
  const afterStop = h1.log.length;
  firstOn.action(0);
  firstOn.click();
  assert.equal(h1.log.length, afterStop, "late callbacks after stop() must do nothing");

  h1.ringer.ring(ring);
  const beforeAll = h1.on();
  h1.ringer.stopAll();
  const afterStopAll = h1.log.length;
  beforeAll.action(1);
  beforeAll.click();
  assert.equal(h1.log.length, afterStopAll, "late callbacks after stopAll() must do nothing");

  // 2. Duplicate action + click (or island act + notification click) dispatches only once.
  const h2 = harness();
  h2.ringer.ring(ring);
  const dupOn = h2.on();
  dupOn.action(0);
  const afterFirstAct = h2.log.length;
  dupOn.click();
  dupOn.action(1);
  assert.equal(h2.log.length, afterFirstAct, "duplicate notification events must not focus or send again");

  h2.ringer.ring(ring);
  const islandOn = h2.on();
  h2.ringer.act("call_ring", "decline");
  const afterIsland = h2.log.length;
  islandOn.click();
  assert.equal(h2.log.length, afterIsland, "notification click after island action must do nothing");

  // 3. Stale callback from a replaced ring does not stop or hijack the active replacement ring.
  const h3 = harness();
  h3.ringer.ring(ring);
  const oldOn = h3.on();
  h3.ringer.ring({ ...ring, body: "Second ring" });
  const newOn = h3.on();
  const afterReplace = h3.log.length;
  oldOn.action(1);
  oldOn.click();
  assert.equal(h3.ringer.size, 1, "stale callback must not cancel the active replacement ring");
  assert.equal(h3.log.length, afterReplace, "stale callback must not focus or send");
  newOn.action(0);
  assert.equal(h3.ringer.size, 0);
  assert.deepEqual(h3.log.slice(afterReplace), ["close", "attention off", "focus", "send call_ring answer"]);
});

test("throwing notification close or attention stop does not leak Dock attention, island state, or remaining rings", () => {
  const log: string[] = [];
  const snapshots: string[][] = [];
  let notifyCount = 0;
  let attentionCount = 0;
  const ringer = new DesktopRinger({
    notify: n => {
      const idx = ++notifyCount;
      log.push(`notify:${idx}:${n.title}`);
      return {
        close: () => {
          log.push(`close:${idx}`);
          if (idx === 1) throw new Error("native notification already invalidated");
        },
      };
    },
    attention: () => {
      const idx = ++attentionCount;
      return () => {
        log.push(`attention-off:${idx}`);
        if (idx === 2) throw new Error("window destroyed");
      };
    },
    showInactive: () => {},
    focus: () => {},
    send: () => {},
  }, rings => void snapshots.push(rings.map(r => r.id)));

  ringer.ring({ ...ring, id: "call_1" });
  ringer.ring({ ...ring, id: "call_2" });
  ringer.ring({ ...ring, id: "call_3" });
  snapshots.length = 0;

  assert.doesNotThrow(() => ringer.stopAll());
  assert.equal(ringer.size, 0);
  assert.deepEqual(log.filter(entry => entry.startsWith("attention-off:")), [
    "attention-off:1",
    "attention-off:2",
    "attention-off:3",
  ], "attention must be cancelled for every ring even when close() or an earlier attention stop throws");
  assert.deepEqual(snapshots.at(-1), [], "changed() must publish empty ring list so the island clears");
});

test("ring rolls back notification and attention when notify, attention, or showInactive throws", () => {
  // 1. notify() throws: no uncaught error and prior ring for the same id is cleanly stopped.
  const log1: string[] = [];
  let failNotify = false;
  const r1 = new DesktopRinger({
    notify: () => {
      if (failNotify) throw new Error("notification rejected");
      return { close: () => void log1.push("close") };
    },
    attention: () => () => void log1.push("attention-off"),
    showInactive: () => {},
    focus: () => {},
    send: () => {},
  });
  r1.ring(ring);
  failNotify = true;
  assert.doesNotThrow(() => r1.ring(ring));
  assert.equal(r1.size, 0);
  assert.deepEqual(log1, ["close", "attention-off"]);

  // 2. attention() throws after notify() succeeded: notification must be closed.
  const log2: string[] = [];
  const r2 = new DesktopRinger({
    notify: () => ({ close: () => void log2.push("close") }),
    attention: () => { throw new Error("bounce failed"); },
    showInactive: () => void log2.push("showInactive"),
    focus: () => {},
    send: () => {},
  });
  assert.doesNotThrow(() => r2.ring(ring));
  assert.equal(r2.size, 0);
  assert.deepEqual(log2, ["close"]);

  // 3. showInactive() throws after notify() and attention() succeeded: both must be rolled back.
  const log3: string[] = [];
  const r3 = new DesktopRinger({
    notify: () => ({ close: () => void log3.push("close") }),
    attention: () => () => void log3.push("attention-off"),
    showInactive: () => { throw new TypeError("Object has been destroyed"); },
    focus: () => {},
    send: () => {},
  });
  assert.doesNotThrow(() => r3.ring(ring));
  assert.equal(r3.size, 0);
  assert.deepEqual(log3, ["close", "attention-off"]);
});
