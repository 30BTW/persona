import { expect, test } from "bun:test";
import { connect, type ConnectorTool, type ConnectorToolAccess, type Contributes, type Manifest } from "./index.ts";
import { CALLS, type ChannelSendParams, type ChannelSendResult, type ChannelEditParams, parseConnectorToolAccess } from "./wire.ts";
import { testFixtures } from "./test-fixtures.ts";

const fixture = new URL("Manifest.custom-contributions.json", testFixtures);

test("connector tool access is a closed generated wire enum", () => {
  const read: ConnectorToolAccess = "read";
  const tool: ConnectorTool = { name: "example_read", description: "Read", input_schema: {}, access: read };
  expect(tool.access).toBe("read");
  expect(parseConnectorToolAccess("write")).toBe("write");
  expect(parseConnectorToolAccess("future_access")).toEqual({ unknown: "future_access" });
});

test("generated contributions keep typed UI and arbitrary JSON keys", async () => {
  const raw = await Bun.file(fixture).json();
  const manifest: Manifest = raw;
  const fields = manifest.contributes!;
  // This object literal must typecheck: custom keys are allowed without weakening the declared UI field's type.
  const contributes: Contributes = {
    ui: fields.ui,
    "example-core.custompoint": fields["example-core.custompoint"],
    "example-core.rules": [{ id: "second", config: { plugin: null, state: [false, "0", 0] } }],
  };
  expect(contributes.ui?.[0].id).toBe("home");
  expect(JSON.parse(JSON.stringify(manifest))).toEqual(raw);
  expect(Object.hasOwn(fields, "__proto__")).toBe(true);
  expect(Object.hasOwn(fields, "constructor")).toBe(true);
  expect(Object.getPrototypeOf(fields)).toBe(Object.prototype);
  expect(Object.hasOwn(Object.prototype, "polluted")).toBe(false);
});

test("SDK manifest and initialize retain custom contributions", async () => {
  const manifest: Manifest = await Bun.file(fixture).json();
  const answers = new Map<string, (frame: any) => void>();
  const connection = connect({
    id: manifest.id,
    version: manifest.version,
    manifest,
    init: (init) => {
      expect(init.info.id).toBe(manifest.id);
      expect(init.granted).toEqual({});
      return manifest.contributes;
    },
  }, (line) => {
    const frame = JSON.parse(line);
    answers.get(frame.id)?.(frame);
  });
  let seq = 0;
  const call = (method: string, params: unknown = {}) => new Promise<any>((resolve) => {
    const id = `custom-${++seq}`;
    answers.set(id, resolve);
    connection.line(JSON.stringify({ id, method, params }));
  });
  try {
    expect((await call("manifest")).result).toEqual(manifest);
    const response = await call("initialize", {
      protocol: 1,
      hub: { build: 0, extension_points: { ui: 2 } },
      extension: { id: manifest.id, version: manifest.version },
      granted: {},
      active: { ui: ["home"], "example-core.custompoint": ["first"], "example-core.rules": ["second"] },
    });
    expect(response.error).toBeUndefined();
    expect(response.result.contributes).toEqual(manifest.contributes);
    expect(Object.getPrototypeOf(response.result.contributes)).toBe(Object.prototype);
    expect(Object.hasOwn(Object.prototype, "polluted")).toBe(false);
  } finally {
    connection.close();
  }
});

test("channel progress receipts settle through a receipt-only edit", () => {
  const send: ChannelSendParams = {
    contribution: "example", ref: "progress", text: "Started", kind: "answer", reply_to: "request", work_pending: true,
  };
  const result = { work_receipt: "receipt" } satisfies ChannelSendResult;
  const settle: ChannelEditParams = { contribution: send.contribution, work_receipt: result.work_receipt };
  expect(CALLS["channel.edit"]).toEqual({ from: "hub", params: "ChannelEditParams", result: "Empty" });
  expect(settle).toEqual({ contribution: "example", work_receipt: "receipt" });
});

test("channel edits require one complete form", () => {
  const edit = { contribution: "example", message_id: "m", text: "" } satisfies ChannelEditParams;
  const receipt = { contribution: "example", work_receipt: "receipt" } satisfies ChannelEditParams;
  expect(edit.text).toBe("");
  expect(receipt.work_receipt).toBe("receipt");
  // @ts-expect-error An edit must say what to change.
  const missing: ChannelEditParams = { contribution: "example" };
  // @ts-expect-error A message edit needs replacement text.
  const incomplete: ChannelEditParams = { contribution: "example", message_id: "m" };
  // @ts-expect-error A receipt must not address a message.
  const mixed: ChannelEditParams = { ...edit, ...receipt };
  // @ts-expect-error A receipt must not carry even an empty replacement.
  const extra: ChannelEditParams = { ...receipt, text: "" };
});
