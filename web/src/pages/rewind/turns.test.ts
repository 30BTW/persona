import { describe, expect, it } from "vitest";
import { evaluateRewindPoint } from "../../lib/rewind-points";
import type { Item } from "../../lib/types";
import { runMbt, type MbtModel } from "../../test/mbt-engine";
import { rewindTurns } from "./turns";

const item = (id: string, seq: number, over: Partial<Item>): Item => ({ id, seq, role: "user", kind: "text", ts: "2026-12-24T08:00:00Z", ...over }) as Item;

describe("rewindTurns", () => {
  it("lists every turn whoever started it, with its source, a line of words and the reply before it", () => {
    const turns = rewindTurns([
      item("u1#0", 1, { text: "first\nquestion" }),
      item("a1#0", 2, { role: "assistant", text: "an answer" }),
      item("u2#0", 3, { text: "raw words for the model", source: { kind: "supervision", title: "Fix the build" } }),
      item("a2#0", 4, { role: "assistant", text: "done" }),
      item("u3#0", 5, { text: "please look", source: { kind: "conversation", title: "Other", conversation_id: "c2" } }),
      item("u4#0", 6, { text: "daily", source: { kind: "patrol", title: "Morning check" } }),
      item("n1#0", 7, { role: "system", kind: "notice", text: "Build finished", wake: true }),
      item("t1#0", 8, { role: "user", kind: "tool_result", text: "ok" }),
    ]);
    expect(turns.map((x) => [x.id, x.source, x.preview, x.replyBefore])).toEqual([
      ["u1#0", "you", "first question", undefined],
      ["u2#0", "supervision", "Fix the build", "a1#0"],
      ["u3#0", "conversation", "please look", "a2#0"],
      ["u4#0", "scheduled", "Morning check", "a2#0"],
      ["n1#0", "background", "Build finished", "a2#0"],
    ]);
    expect(turns.filter((x) => x.text).map((x) => x.id)).toEqual(["u1#0"]);
  });

  it("starts no turn at a message taken in midway or taken back, and keeps the blocks of one message together", () => {
    const turns = rewindTurns([
      item("u1#0", 1, { kind: "image" }),
      item("u1#1", 1, { text: "with a picture" }),
      item("q#0", 2, { text: "typed while it worked", queued: true }),
      item("w#0", 3, { text: "taken back", withdrawn: true }),
    ]);
    expect(turns.map((x) => [x.id, x.preview, x.text, x.item.image_only])).toEqual([["u1#1", "with a picture", "with a picture", false]]);
  });

  it("preserves before_compact, retired_segment, has_images, full text, and synced item id across multi-block turns", () => {
    const turns = rewindTurns([
      // Image block carries before_compact; trailing supervision block must not erase it.
      item("u1#0", 1, { kind: "image", before_compact: true }),
      item("u1#1", 1, { text: "check build", source: { kind: "supervision", title: "Fix build" } }),
      // Text block followed by image block with retired_segment must propagate both flags.
      item("u2#0", 2, { text: "part one" }),
      item("u2#1", 2, { kind: "image", retired_segment: true }),
      // Image then two text blocks must keep has_images, combined text, and synced item.id.
      item("u3#0", 3, { kind: "image" }),
      item("u3#1", 3, { text: "line one" }),
      item("u3#2", 3, { text: "line two", before_compact: true }),
    ]);

    expect(turns).toHaveLength(3);
    expect(turns[0]!.item.before_compact).toBe(true);
    expect(turns[0]!.item.has_images).toBe(true);
    expect(turns[0]!.item.id).toBe(turns[0]!.id);

    expect(turns[1]!.item.retired_segment).toBe(true);
    expect(turns[1]!.item.has_images).toBe(true);
    expect(turns[1]!.item.image_only).toBe(false);

    expect(turns[2]!.id).toBe("u3#1");
    expect(turns[2]!.item.id).toBe("u3#1");
    expect(turns[2]!.text).toBe("line one\nline two");
    expect(turns[2]!.item.text).toBe("line one\nline two");
    expect(turns[2]!.item.has_images).toBe(true);
    expect(turns[2]!.item.image_only).toBe(false);
    expect(turns[2]!.item.before_compact).toBe(true);

    // Downstream rewind eligibility must refuse pre-compact and retired multi-block turns.
    const baseSession = {
      session_id: "s1",
      assistant: true,
      state: "idle",
      capabilities: { rewind: true, rewind_any_point: true, send: true, edit_in_place: true },
    };
    expect(evaluateRewindPoint({ viewer_role: "full", session: baseSession, item: turns[0]!.item }).block_reason).toBe("before_compact");
    expect(evaluateRewindPoint({ viewer_role: "full", session: baseSession, item: turns[1]!.item }).block_reason).toBe("retired_segment");
    expect(evaluateRewindPoint({ viewer_role: "full", session: baseSession, item: turns[2]!.item }).block_reason).toBe("before_compact");

    // Older server without edit_in_place must see has_images=true on mixed image+text turns.
    const legacySession = {
      session_id: "s1",
      assistant: true,
      state: "idle",
      capabilities: { rewind: true, rewind_any_point: false, send: true, edit_in_place: false },
    };
    const mixed = rewindTurns([
      item("m1#0", 4, { text: "hello" }),
      item("m1#1", 4, { kind: "image" }),
    ])[0]!;
    expect(mixed.item.has_images).toBe(true);
    expect(evaluateRewindPoint({ viewer_role: "full", session: legacySession, item: mixed.item }).can_rewind).toBe(true);
  });

  it("satisfies multi-block aggregation invariants across bounded seeded MBT interleavings", () => {
    type BlockAction =
      | { kind: "new_text"; text: string; beforeCompact: boolean; retired: boolean; supervision: boolean }
      | { kind: "new_image"; beforeCompact: boolean; retired: boolean }
      | { kind: "append_text"; text: string; beforeCompact: boolean; retired: boolean; supervision: boolean }
      | { kind: "append_image"; beforeCompact: boolean; retired: boolean }
      | { kind: "assistant_reply" }
      | { kind: "queued_or_withdrawn"; withdrawn: boolean };

    interface State {
      items: Item[];
      nextEntry: number;
      nextSeq: number;
      currentEntry: string | null;
      currentPart: number;
    }

    const model: MbtModel<State, BlockAction, ReturnType<typeof rewindTurns>> = {
      name: "rewind-turns-multiblock",
      initial: () => ({ items: [], nextEntry: 1, nextSeq: 1, currentEntry: null, currentPart: 0 }),
      actions: (state, rng) => {
        const list: BlockAction[] = [
          { kind: "new_text", text: `msg-${state.nextSeq}`, beforeCompact: rng.bool(0.3), retired: rng.bool(0.2), supervision: rng.bool(0.25) },
          { kind: "new_image", beforeCompact: rng.bool(0.3), retired: rng.bool(0.2) },
          { kind: "assistant_reply" },
          { kind: "queued_or_withdrawn", withdrawn: rng.bool(0.5) },
        ];
        if (state.currentEntry) {
          list.push(
            { kind: "append_text", text: `part-${state.currentPart}`, beforeCompact: rng.bool(0.35), retired: rng.bool(0.25), supervision: rng.bool(0.25) },
            { kind: "append_image", beforeCompact: rng.bool(0.35), retired: rng.bool(0.25) },
          );
        }
        return list;
      },
      step: (state, action) => {
        const nextItems = [...state.items];
        let nextEntry = state.nextEntry;
        let nextSeq = state.nextSeq;
        let currentEntry = state.currentEntry;
        let currentPart = state.currentPart;
        if (action.kind === "new_text" || action.kind === "new_image") {
          const entry = `u${nextEntry++}`;
          const seq = nextSeq++;
          nextItems.push(item(`${entry}#0`, seq, action.kind === "new_image"
            ? { kind: "image", before_compact: action.beforeCompact || undefined, retired_segment: action.retired || undefined }
            : {
                kind: "text",
                text: action.text,
                before_compact: action.beforeCompact || undefined,
                retired_segment: action.retired || undefined,
                ...(action.supervision ? { source: { kind: "supervision", title: "Sup" } } : {}),
              }));
          currentEntry = entry;
          currentPart = 1;
        } else if ((action.kind === "append_text" || action.kind === "append_image") && currentEntry) {
          const seq = nextItems.find((x) => x.id.startsWith(`${currentEntry}#`))?.seq ?? nextSeq;
          const part = currentPart++;
          nextItems.push(item(`${currentEntry}#${part}`, seq, action.kind === "append_image"
            ? { kind: "image", before_compact: action.beforeCompact || undefined, retired_segment: action.retired || undefined }
            : {
                kind: "text",
                text: action.text,
                before_compact: action.beforeCompact || undefined,
                retired_segment: action.retired || undefined,
                ...(action.supervision ? { source: { kind: "supervision", title: "Sup" } } : {}),
              }));
        } else if (action.kind === "assistant_reply") {
          nextItems.push(item(`a${nextEntry++}#0`, nextSeq++, { role: "assistant", kind: "text", text: "reply" }));
          currentEntry = null;
          currentPart = 0;
        } else if (action.kind === "queued_or_withdrawn") {
          nextItems.push(item(`q${nextEntry++}#0`, nextSeq++, action.withdrawn ? { text: "skip", withdrawn: true } : { text: "skip", queued: true }));
        }
        const nextState: State = { items: nextItems, nextEntry, nextSeq, currentEntry, currentPart };
        return { state: nextState, observed: rewindTurns(nextItems) };
      },
      invariants: ({ stateAfter, observed }) => {
        const errors: string[] = [];
        const byEntry = new Map<string, Item[]>();
        for (const it of stateAfter.items) {
          if (it.role !== "user" || it.queued || it.withdrawn) continue;
          const entry = it.id.split("#")[0]!;
          const arr = byEntry.get(entry) ?? [];
          arr.push(it);
          byEntry.set(entry, arr);
        }
        if (observed.length !== byEntry.size) {
          errors.push(`expected ${byEntry.size} turns, got ${observed.length}`);
          return errors;
        }
        for (const turn of observed) {
          const entry = turn.id.split("#")[0]!;
          const blocks = byEntry.get(entry);
          if (!blocks) {
            errors.push(`unexpected turn entry ${entry}`);
            continue;
          }
          if (turn.item.id !== turn.id) errors.push(`item.id ${turn.item.id} !== turn.id ${turn.id}`);
          const expectBeforeCompact = blocks.some((b) => Boolean(b.before_compact));
          const expectRetired = blocks.some((b) => Boolean(b.retired_segment));
          const expectHasImages = blocks.some((b) => b.kind === "image");
          const expectHasText = blocks.some((b) => b.kind === "text" && Boolean(b.text?.trim()));
          if (Boolean(turn.item.before_compact) !== expectBeforeCompact) {
            errors.push(`${entry}: before_compact mismatch (${String(turn.item.before_compact)} vs ${String(expectBeforeCompact)})`);
          }
          if (Boolean(turn.item.retired_segment) !== expectRetired) {
            errors.push(`${entry}: retired_segment mismatch (${String(turn.item.retired_segment)} vs ${String(expectRetired)})`);
          }
          if (Boolean(turn.item.has_images) !== expectHasImages) {
            errors.push(`${entry}: has_images mismatch (${String(turn.item.has_images)} vs ${String(expectHasImages)})`);
          }
          if (Boolean(turn.item.image_only) !== (expectHasImages && !expectHasText)) {
            errors.push(`${entry}: image_only mismatch`);
          }
          if (turn.source === "you" && turn.text && turn.item.text !== turn.text) {
            errors.push(`${entry}: item.text "${turn.item.text}" !== turn.text "${turn.text}"`);
          }
        }
        return errors;
      },
    };

    for (const seed of [101, 202, 303, 404, 505, 606, 707, 808]) {
      const result = runMbt(model, seed, { steps: 24 });
      expect(result.ok, result.violation?.invariant).toBe(true);
    }
  });
});
