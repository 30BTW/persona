// @vitest-environment jsdom
// The queue wait row's "View output" action is governed by core/conversation.queue-wait (#45619).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import * as client from "../../lib/ui-placements-client";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import type { BackgroundTask } from "../../lib/types";
import { QueueWaitInspector } from "./QueueBackgroundWait";
import { QUEUE_VIEW_OUTPUT, QUEUE_WAIT_REGION } from "./queue-wait-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const task: BackgroundTask = {
  id: "bg-1",
  kind: "shell",
  command: "npm test",
  started_at: new Date(Date.now() - 10_000).toISOString(),
  output_file: "/tmp/out.log",
};

function feed(visibility?: "hidden" | "pinned"): PublicPlacements | undefined {
  if (!visibility) return undefined;
  const bucket = {
    scope: "web:regular",
    region_id: QUEUE_WAIT_REGION,
    entries: [{ id: QUEUE_VIEW_OUTPUT, visibility, binding: { hosts: ["web"] } }],
  } as unknown as UIPlacementBucket;
  return {
    layout: { baseline: [bucket], overrides: [] },
    recommendation: { baseline: [bucket] },
  } as unknown as PublicPlacements;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent() { return false; },
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function render(placements: PublicPlacements | undefined, onOpen: () => void = () => {}) {
  vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(placements);
  await act(async () => {
    root.render(
      <QueueWaitInspector
        waitTasks={[task]}
        open
        inspectorId="wait-inspector"
        toggleRef={{ current: null }}
        hasBelow={false}
        onClose={() => {}}
        onOpenBackgroundTask={onOpen}
      />,
    );
  });
}

const outputButton = () => host.querySelector<HTMLButtonElement>("[data-wait-output='bg-1']");
const copyButton = () => host.querySelector<HTMLButtonElement>("[data-wait-copy='bg-1']");

describe("Queue wait View output placement", () => {
  it("shows the action with no layout data and keeps copy command available", async () => {
    const onOpen = vi.fn();
    await render(undefined, onOpen);
    expect(outputButton()).toBeTruthy();
    expect(copyButton()).toBeTruthy();
    await act(async () => outputButton()!.click());
    expect(onOpen).toHaveBeenCalledTimes(1);
  });

  it("keeps the action on an older hub that does not know the region", async () => {
    await render({ layout: { baseline: [], overrides: [] }, recommendation: { baseline: [] } } as unknown as PublicPlacements);
    expect(outputButton()).toBeTruthy();
  });

  it("hides the action when the entry is hidden but leaves the atomic copy button", async () => {
    await render(feed("hidden"));
    expect(outputButton()).toBeNull();
    expect(copyButton()).toBeTruthy();
  });

  it("restores the action when pinned again", async () => {
    await render(feed("pinned"));
    expect(outputButton()).toBeTruthy();
  });
});
