// @vitest-environment jsdom
// A machine-switch field (format machine) honors max_items before saving: a maximum of one replaces the current
// computer (after x-confirm when the field asks first), and a larger maximum stops at the limit with an explanation.
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import { setAt, type ExtensionField, type Json, type JsonObject } from "../../../lib/extensions";
import { getState } from "../../../lib/store";
import { FieldRow } from "./ExtensionConfiguration";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let saves: { path: string[]; value: Json | undefined }[] = [];

function Harness({ field, initial }: { field: ExtensionField; initial: JsonObject }) {
  const [draft, setDraft] = useState<JsonObject>(initial);
  return (
    <FieldRow
      field={field}
      path={[field.name]}
      draft={draft}
      typed={{}}
      errors={{}}
      problems={{}}
      onEdit={(path, value) => setDraft((prev) => setAt(prev, path, value))}
      onType={() => {}}
      onSaveNow={(path, value) => {
        saves.push({ path, value });
        setDraft((prev) => setAt(prev, path, value));
      }}
      computers={false}
      launchers={{ list: [], loading: false }}
      scopeFields={[field]}
    />
  );
}

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const switchFor = (name: string) => host.querySelector<HTMLButtonElement>(`button[role="switch"][aria-label="${name}"]`)!;
const dialogButton = (text: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === text);

const machineField = (max_items: number, confirm?: string): ExtensionField => ({
  name: "machines",
  type: "array",
  title: "Computers",
  max_items,
  confirm,
  items: { name: "items", type: "string", format: "machine" },
});

beforeEach(async () => {
  saves = [];
  setPairedToken("");
  await initI18n("en");
  getState().machines = [
    { id: "box-1", name: "Work Box", online: true, os: "linux" },
    { id: "box-2", name: "Home Box", online: true, os: "linux" },
    { id: "box-3", name: "Lab Box", online: true, os: "linux" },
  ] as never;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  getState().machines = [];
});

describe("ExtensionConfiguration machine switches", () => {
  it("replaces the current computer for a maximum of one after the field's confirm step", async () => {
    const field = machineField(1, "Run the plugin on this computer?");
    await act(async () => root.render(<Harness field={field} initial={{ machines: ["box-1"] }} />));
    await flush();

    expect(switchFor("Work Box").getAttribute("aria-checked")).toBe("true");
    expect(switchFor("Home Box").getAttribute("aria-checked")).toBe("false");

    await act(async () => { switchFor("Home Box").click(); });
    await flush();
    expect(saves).toEqual([]);
    expect(document.body.textContent).toContain(t("settings-extensions.turn_on_title", { name: "Home Box" }));

    await act(async () => { dialogButton(t("settings-extensions.turn_on"))!.click(); });
    await flush();
    expect(saves).toEqual([{ path: ["machines"], value: ["box-2"] }]);
    expect(switchFor("Work Box").getAttribute("aria-checked")).toBe("false");
    expect(switchFor("Home Box").getAttribute("aria-checked")).toBe("true");
  });

  it("replaces the current computer at once when the field does not ask first", async () => {
    const field = machineField(1);
    await act(async () => root.render(<Harness field={field} initial={{ machines: ["box-1"] }} />));
    await flush();

    await act(async () => { switchFor("Home Box").click(); });
    await flush();
    expect(saves).toEqual([{ path: ["machines"], value: ["box-2"] }]);
  });

  it("stops at a larger maximum with an explanation until one is turned off", async () => {
    const field = machineField(2);
    await act(async () => root.render(<Harness field={field} initial={{ machines: ["box-1", "box-2"] }} />));
    await flush();

    expect(switchFor("Lab Box").disabled).toBe(true);
    expect(host.textContent).toContain(t("settings-extensions.machine_limit", { count: 2 }));
    await act(async () => { switchFor("Lab Box").click(); });
    await flush();
    expect(saves).toEqual([]);

    await act(async () => { switchFor("Work Box").click(); });
    await flush();
    expect(saves).toEqual([{ path: ["machines"], value: ["box-2"] }]);
    expect(switchFor("Lab Box").disabled).toBe(false);
    expect(host.textContent).not.toContain(t("settings-extensions.machine_limit", { count: 2 }));
  });
});
