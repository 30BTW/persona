import { beforeEach, describe, expect, it } from "vitest";
import { surfaceID, type SurfaceStreamFrame } from "./extension-wire";
import {
  applySurfaceStreamEnvelope,
  getConversationSurfaces,
  resetSurfaceStreams,
  SurfaceStreamReducer,
} from "./surface-stream";

describe("stream protocol 2 (assistant_surface_stream) consumer", () => {
  beforeEach(() => {
    resetSurfaceStreams();
  });

  it("progressively applies begin -> patch_model -> patch_section -> patch_item -> commit and unlocks only on Hub registration", () => {
    const r = new SurfaceStreamReducer("surf-1");
    expect(r.readOnly).toBe(true);

    expect(
      r.applyFrame({
        op: "surface_begin",
        protocol: 2,
        surface_id: surfaceID("surf-1"),
        seq: 1,
        ui_version: 14,
        title: "Decode",
        fallback: "Fallback text",
        display_mode: "inline",
        model: { batch: 32, extra: "drop-me" },
      }).ok,
    ).toBe(true);
    expect(r.readOnly).toBe(true);
    // Persistent reply/open blocked while streaming; local Action.set permitted.
    expect(r.canExecuteAction({ reply: "Send" })).toBe(false);
    expect(r.canExecuteAction({ open: "https://example.com" })).toBe(false);
    expect(r.canExecuteAction({ set: { batch: 128 } })).toBe(true);

    // RFC 7396 Merge Patch: updates batch, deletes extra
    expect(
      r.applyFrame({
        op: "patch_model",
        protocol: 2,
        surface_id: surfaceID("surf-1"),
        seq: 2,
        patch: { batch: 128, extra: null },
      }).ok,
    ).toBe(true);
    expect(r.snapshot().model).toEqual({ batch: 128 });

    expect(
      r.applyFrame({
        op: "patch_section",
        protocol: 2,
        surface_id: surfaceID("surf-1"),
        seq: 3,
        section_key: "main",
        title: "Metrics",
      }).ok,
    ).toBe(true);

    expect(
      r.applyFrame({
        op: "patch_item",
        protocol: 2,
        surface_id: surfaceID("surf-1"),
        seq: 4,
        section_key: "main",
        item_key: "t1",
        item: { type: "text", key: "t1", text: { $expr: ["fmt", "B={0}", ["get", "batch"]] } } as never,
      }).ok,
    ).toBe(true);
    expect(r.readOnly).toBe(true);

    // Commit without hub registration keeps readonly locked
    const rUnreg = new SurfaceStreamReducer("surf-unreg");
    rUnreg.applyFrame({
      op: "surface_begin",
      protocol: 2,
      surface_id: surfaceID("surf-unreg"),
      seq: 1,
      ui_version: 14,
      fallback: "fb",
    });
    rUnreg.applyFrame(
      { op: "surface_commit", protocol: 2, surface_id: surfaceID("surf-unreg"), seq: 2, registered: false },
      { hubReadonly: true },
    );
    expect(rUnreg.readOnly).toBe(true);

    // Authoritative Hub commit with registered: true and readonly: false unlocks persistent reply/open
    expect(
      r.applyFrame(
        {
          op: "surface_commit",
          protocol: 2,
          surface_id: surfaceID("surf-1"),
          seq: 5,
          registered: true,
          view_key: "view_123",
          version: 1,
        },
        { hubReadonly: false },
      ).ok,
    ).toBe(true);
    expect(r.readOnly).toBe(false);
    expect(r.canExecuteAction({ reply: "Send" })).toBe(true);
    expect(r.canExecuteAction({ open: "https://example.com" })).toBe(true);
    expect(r.buildRawView()).toMatchObject({
      title: "Decode",
      fallback: "Fallback text",
      model: { batch: 128 },
    });
  });

  it("enforces monotonic seq, protocol 2, prototype-key rejection, and safe surface_abort", () => {
    const r = new SurfaceStreamReducer("surf-2");
    expect(
      r.applyFrame({
        op: "surface_begin",
        protocol: 1 as never,
        surface_id: surfaceID("surf-2"),
        seq: 1,
        ui_version: 14,
        fallback: "fb",
      }).ok,
    ).toBe(false);

    expect(
      r.applyFrame({
        op: "surface_begin",
        protocol: 2,
        surface_id: surfaceID("surf-2"),
        seq: 2,
        ui_version: 14,
        fallback: "Initial fallback",
      }).ok,
    ).toBe(true);

    // Out-of-order seq rejected
    expect(
      r.applyFrame({
        op: "patch_model",
        protocol: 2,
        surface_id: surfaceID("surf-2"),
        seq: 2,
        patch: { a: 1 },
      }).ok,
    ).toBe(false);

    // Prototype pollution key in patch_model rejected
    expect(
      r.applyFrame({
        op: "patch_model",
        protocol: 2,
        surface_id: surfaceID("surf-2"),
        seq: 3,
        patch: JSON.parse('{"constructor": "pwn"}'),
      }).ok,
    ).toBe(false);

    // Abort transitions to safe fallback and stays locked
    expect(
      r.applyFrame({
        op: "surface_abort",
        protocol: 2,
        surface_id: surfaceID("surf-2"),
        seq: 4,
        reason: "validation_failed",
        fallback: "Safe abort fallback",
      }).ok,
    ).toBe(true);
    expect(r.readOnly).toBe(true);
    expect(r.snapshot().state).toBe("aborted");
    expect(r.snapshot().fallback).toBe("Safe abort fallback");
    expect(r.canExecuteAction({ set: { x: 1 } })).toBe(false);
  });

  it("updates the reactive conversation store on assistant_surface_stream envelopes", () => {
    const frame: SurfaceStreamFrame = {
      op: "surface_begin",
      protocol: 2,
      surface_id: surfaceID("surf-ws"),
      seq: 1,
      ui_version: 14,
      fallback: "WS fallback",
    };
    const res = applySurfaceStreamEnvelope({
      type: "assistant_surface_stream",
      conversation: "conv-1",
      surface_id: surfaceID("surf-ws"),
      readonly: true,
      frame,
    });
    expect(res.ok).toBe(true);
    expect(getConversationSurfaces("conv-1")["surf-ws"]?.readonly).toBe(true);
  });

  it("preserves existing section title/footer on empty patch and reorders existing sections and items via before_*", () => {
    const r = new SurfaceStreamReducer("surf-order");
    const sid = surfaceID("surf-order");
    expect(
      r.applyFrame({
        op: "surface_begin",
        protocol: 2,
        surface_id: sid,
        seq: 1,
        ui_version: 14,
        fallback: "Order fallback",
      }).ok,
    ).toBe(true);

    expect(
      r.applyFrame({
        op: "patch_section",
        protocol: 2,
        surface_id: sid,
        seq: 2,
        section_key: "sec-a",
        title: "Section A",
        footer: "Footer A",
      }).ok,
    ).toBe(true);
    expect(
      r.applyFrame({
        op: "patch_section",
        protocol: 2,
        surface_id: sid,
        seq: 3,
        section_key: "sec-b",
        title: "Section B",
      }).ok,
    ).toBe(true);

    // Patch existing sec-a with empty title/footer + move sec-b before sec-a
    expect(
      r.applyFrame({
        op: "patch_section",
        protocol: 2,
        surface_id: sid,
        seq: 4,
        section_key: "sec-a",
        title: "",
        footer: "",
      }).ok,
    ).toBe(true);
    expect(
      r.applyFrame({
        op: "patch_section",
        protocol: 2,
        surface_id: sid,
        seq: 5,
        section_key: "sec-b",
        before_section: "sec-a",
      }).ok,
    ).toBe(true);

    let snap = r.snapshot();
    expect(snap.sections.map((s) => s.key)).toEqual(["sec-b", "sec-a"]);
    expect(snap.sections[1].title).toBe("Section A");
    expect(snap.sections[1].footer).toBe("Footer A");

    // Add items i1, i2, i3 then reorder existing i3 before i1
    expect(
      r.applyFrame({
        op: "patch_item",
        protocol: 2,
        surface_id: sid,
        seq: 6,
        section_key: "sec-a",
        item_key: "i1",
        item: { type: "text", key: "i1", text: "One" } as never,
      }).ok,
    ).toBe(true);
    expect(
      r.applyFrame({
        op: "patch_item",
        protocol: 2,
        surface_id: sid,
        seq: 7,
        section_key: "sec-a",
        item_key: "i2",
        item: { type: "text", key: "i2", text: "Two" } as never,
      }).ok,
    ).toBe(true);
    expect(
      r.applyFrame({
        op: "patch_item",
        protocol: 2,
        surface_id: sid,
        seq: 8,
        section_key: "sec-a",
        item_key: "i3",
        item: { type: "text", key: "i3", text: "Three" } as never,
      }).ok,
    ).toBe(true);
    expect(
      r.applyFrame({
        op: "patch_item",
        protocol: 2,
        surface_id: sid,
        seq: 9,
        section_key: "sec-a",
        item_key: "i3",
        before_item: "i1",
        item: { type: "text", key: "i3", text: "Three moved" } as never,
      }).ok,
    ).toBe(true);

    snap = r.snapshot();
    const secA = snap.sections.find((s) => s.key === "sec-a")!;
    expect(secA.items.map((it) => it.key)).toEqual(["i3", "i1", "i2"]);
    expect(secA.items[0].text).toBe("Three moved");
  });
});
