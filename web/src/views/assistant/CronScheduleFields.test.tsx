// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { getState, patchAssistant } from "../../lib/store";
import { blankTask, withRepeat, type Task } from "../../lib/routines";
import { createPrng } from "../../test/mbt-engine";
import { Toasts } from "../../ui/atoms";
import { CronScheduleFields } from "./CronScheduleFields";
import { TaskEditor } from "./TaskEditor";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let writes: Record<string, unknown>[];
let task: Task;
const onSaved = vi.fn();
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

beforeAll(() => initI18n("en"));
afterAll(() => initI18n("zh-Hans"));
beforeEach(() => {
  writes = [];
  onSaved.mockClear();
  task = { ...withRepeat(blankTask(), "cron", new Date()), id: "job", title: "Review", prompt: "Review notes", cron: "30 9 * * 1-5" };
  Object.assign(getState(), { features: ["task_cron"], assistant: { machine_id: "server", timezone: "UTC", conversations: [] }, machines: [] });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/api/v1/assistant/tasks/cron") {
      const cron = url.searchParams.get("cron") ?? "";
      if (cron === "bad" || cron.startsWith("bad ")) return json({ error: "Invalid Cron expression" }, 400);
      return json({ cron, text: "Validated by the hub", timezone: "UTC", next_runs: [] });
    }
    if (url.pathname === "/api/v1/assistant/tasks/job" && init?.method === "PUT") {
      const body = JSON.parse(String(init.body));
      writes.push(body);
      task = { ...task, ...body };
      return json({ task });
    }
    if (url.pathname === "/api/v1/assistant/runs") return json({ runs: [] });
    return json({ error: "not found" }, 404);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const flush = async (ms = 0) => {
  for (let i = 0; i < 8; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); });
};
const open = async () => {
  await act(async () => root.render(<><TaskEditor task={task} onClose={() => {}} onSaved={onSaved} onDeleted={() => {}} /><Toasts /></>));
  await flush(40); // lets the real 300 ms Cron validation timer finish
};
const editor = () => document.querySelector<HTMLElement>("[data-cron-schedule]")!;
const advanced = () => editor().querySelector<HTMLElement>("[data-cron-advanced]")!;
/** The raw Cron fold's header: aria-expanded says whether it is open; what it holds mounts when it opens. */
const advancedHeader = () => advanced().querySelector<HTMLButtonElement>(":scope > button[aria-expanded]")!;
const advancedOpen = () => advancedHeader().getAttribute("aria-expanded") === "true";
const raw = () => advanced().querySelector<HTMLInputElement>("input")!;
/** The expression the folded header shows (the raw field itself mounts when the fold opens). */
const shownCron = () => advancedHeader().querySelector("code")!.textContent;
const frequency = () => editor().querySelector<HTMLSelectElement>("select")!;
const time = () => editor().querySelector<HTMLInputElement>('input[type="time"]')!;
const save = () => [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "Save")!;
const change = async (element: HTMLInputElement | HTMLSelectElement, value: string) => {
  await act(async () => {
    const prototype = element instanceof HTMLSelectElement ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
    Object.getOwnPropertyDescriptor(prototype, "value")!.set!.call(element, value);
    element.dispatchEvent(new Event(element instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
  });
};
const click = async (element: HTMLElement) => { await act(async () => element.click()); };

describe("structured Cron editor", () => {
  it("refreshes the hub preview when the assistant time zone changes with the editor open", async () => {
    await open();
    const previews = () => vi.mocked(fetch).mock.calls.filter(([url]) => String(url).includes("/assistant/tasks/cron?"));
    expect(previews()).toHaveLength(1);
    await act(async () => patchAssistant({ timezone: "Asia/Shanghai", timezone_picked: true }));
    await flush(40);
    expect(previews()).toHaveLength(2);
    expect(shownCron()).toBe(task.cron);
  });

  it("fills weekdays from Cron, compiles a time edit and saves that exact expression", async () => {
    await open();
    expect(frequency().value).toBe("weekdays");
    expect(time().value).toBe("09:30");
    expect(editor().querySelector("[data-cron-summary]")!.textContent).toBe("Every weekday at 09:30");
    expect(advancedOpen()).toBe(false);

    await change(time(), "10:45");
    await flush(40);
    expect(shownCron()).toBe("45 10 * * 1-5");
    expect(editor().querySelector("[data-cron-summary]")!.textContent).toBe("Every weekday at 10:45");
    await click(save());
    await flush();
    expect(writes).toHaveLength(1);
    expect(writes[0]).toMatchObject({ repeat: "cron", cron: "45 10 * * 1-5" });
  });

  it("supports multiple weekdays and monthly dates, including day 31", async () => {
    await open();
    await change(frequency(), "weekly");
    for (const day of ["Wed", "Fri"]) await click(editor().querySelector(`button[aria-label="${day}"]`)!);
    expect(shownCron()).toBe("30 9 * * 1,3,5");
    expect(editor().querySelector("[data-cron-summary]")!.textContent).toBe("Every Mon, Wed, Fri at 09:30");

    await change(frequency(), "monthly");
    await change(editor().querySelectorAll<HTMLSelectElement>("select")[1], "31");
    expect(shownCron()).toBe("30 9 31 * *");
    expect(editor().textContent).toContain("Days 29–31 are skipped");
  });

  it("syncs a standard raw edit back to the controls and blocks an invalid expression", async () => {
    await open();
    await click(advancedHeader());
    expect(advancedOpen()).toBe(true);
    await change(raw(), "0 18 * * 1,3");
    expect(frequency().value).toBe("weekly");
    expect(time().value).toBe("18:00");
    expect(editor().querySelector('button[aria-label="Mon"]')!.getAttribute("aria-pressed")).toBe("true");
    expect(editor().querySelector('button[aria-label="Wed"]')!.getAttribute("aria-pressed")).toBe("true");

    await change(raw(), "bad");
    await flush(40);
    expect(advancedOpen()).toBe(true);
    expect(frequency().value).toBe("custom");
    expect(raw().value).toBe("bad");
    expect(document.body.textContent).toContain("Use 5 fields: minute, hour, day of month, month, and day of week.");
    expect(save().disabled).toBe(true);
    await click(save());
    expect(writes).toEqual([]);
  });

  it("blocks a fast save before the edited Cron has been validated", async () => {
    await open();
    await click(advancedHeader());
    const previousFetch = fetch;
    let resolvePending!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { resolvePending = resolve; });
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      if (url.pathname === "/api/v1/assistant/tasks/cron" && url.searchParams.get("cron") === "bad bad bad bad bad") return pending;
      return previousFetch(input, init);
    }));

    act(() => {
      const input = raw();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "bad bad bad bad bad");
      input.dispatchEvent(new Event("input", { bubbles: true }));
      expect(save().disabled).toBe(true);
      save().click();
    });
    await flush(40); // the request has started, but its response is deliberately still pending
    expect(save().disabled).toBe(true);
    expect(writes).toEqual([]);

    resolvePending(json({ error: "Invalid Cron expression" }, 400));
    await flush();
    expect(document.body.textContent).toContain("Invalid Cron expression");
    expect(raw().getAttribute("aria-invalid")).toBe("true");
    expect(editor().querySelector('[role="alert"]')!.textContent).toBe("Invalid Cron expression");
    expect(raw().getAttribute("aria-describedby")).toBe(editor().querySelector('[role="alert"]')!.id);
    expect(save().disabled).toBe(true);
    expect(writes).toEqual([]);
  });

  it("leaves an unchanged saved task runnable while its Cron preview is pending or fails", async () => {
    const previousFetch = fetch;
    let resolvePending!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { resolvePending = resolve; });
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      if (url.pathname === "/api/v1/assistant/tasks/cron") return pending;
      return previousFetch(input, init);
    }));
    await open();
    const runNow = [...document.querySelectorAll<HTMLButtonElement>("button")]
      .find((button) => button.textContent === "Run now")!;
    expect(advancedOpen()).toBe(false);
    expect(runNow.disabled).toBe(false);
    expect(save().disabled).toBe(true);

    resolvePending(json({ error: "Invalid Cron expression" }, 400));
    await flush();
    expect(runNow.disabled).toBe(false);
    expect(save().parentElement!.querySelector("span.mr-auto")!.textContent).toBe("");

    const title = document.querySelector<HTMLInputElement>('[role="dialog"] input:not([type])')!;
    await change(title, "Review again");
    expect(runNow.disabled).toBe(true);
    expect(save().parentElement!.querySelector("span.mr-auto")!.textContent).toBe("Invalid Cron expression");
  });

  it("keeps a validated Cron saveable when its selected example is clicked again", async () => {
    task = { ...task, cron: "0 9 * * 1-5" };
    await open();
    const title = document.querySelector<HTMLInputElement>('[role="dialog"] input:not([type])')!;
    await change(title, "Review again");
    expect(save().disabled).toBe(false);
    await click(advancedHeader());
    const selected = editor().querySelector<HTMLButtonElement>('button[title="0 9 * * 1-5"]')!;
    expect(selected.getAttribute("aria-pressed")).toBe("true");
    await click(selected);
    expect(raw().value).toBe("0 9 * * 1-5");
    expect(save().disabled).toBe(false);
  });

  it("keeps an empty time field mounted and blocks saving until a replacement is chosen", async () => {
    await open();
    await change(time(), "");
    expect(time().value).toBe("");
    expect(shownCron()).toBe("30 9 * * 1-5");
    expect(editor().textContent).toContain("Choose a time.");
    expect(save().disabled).toBe(true);
    await click(save());
    expect(writes).toEqual([]);

    await change(time(), "10:45");
    await flush(40);
    expect(shownCron()).toBe("45 10 * * 1-5");
    expect(save().disabled).toBe(false);
  });

  it("keeps a hub-supported Cron alias in Custom and saves it unchanged", async () => {
    task = { ...task, cron: "@daily" };
    await open();
    expect(frequency().value).toBe("custom");
    expect(advancedOpen()).toBe(true);
    expect(raw().value).toBe("@daily");
    expect(raw().getAttribute("aria-invalid")).toBeNull();

    const title = document.querySelector<HTMLInputElement>('[role="dialog"] input:not([type])')!;
    await change(title, "Daily alias");
    expect(save().disabled).toBe(false);
    await click(save());
    await flush();
    expect(writes).toHaveLength(1);
    expect(writes[0].cron).toBe("@daily");
  });

  it("opens a complex custom rule in advanced mode and preserves it on save", async () => {
    task = { ...task, cron: "*/15 * * * *" };
    await open();
    expect(frequency().value).toBe("custom");
    expect(advancedOpen()).toBe(true);
    expect(raw().value).toBe("*/15 * * * *");
    expect(editor().querySelector("[data-cron-custom]")!.textContent).toContain("stays unchanged");

    const title = document.querySelector<HTMLInputElement>('[role="dialog"] input:not([type])')!;
    await change(title, "Custom review");
    await click(save());
    await flush();
    expect(writes).toHaveLength(1);
    expect(writes[0].cron).toBe("*/15 * * * *");
    expect(onSaved).toHaveBeenCalledWith(expect.objectContaining({ cron: "*/15 * * * *" }));
  });

  it("restores the time field and clears the required-time block when the original time is re-entered", async () => {
    await open();
    const title = document.querySelector<HTMLInputElement>('[role="dialog"] input:not([type])')!;
    await change(title, "Review edited");
    expect(save().disabled).toBe(false);

    await change(time(), "");
    expect(time().value).toBe("");
    expect(editor().textContent).toContain("Choose a time.");
    expect(save().disabled).toBe(true);

    // Re-entering the original 09:30 compiles back to the same Cron string; it must clear the empty draft and re-enable Save.
    await change(time(), "09:30");
    expect(time().value).toBe("09:30");
    expect(editor().textContent).not.toContain("Choose a time.");
    expect(save().disabled).toBe(false);
  });

  it("preserves prior validation outcome on whitespace-only raw Cron edits instead of sticking on checking", async () => {
    await open();
    const title = document.querySelector<HTMLInputElement>('[role="dialog"] input:not([type])')!;
    await change(title, "Review with spaces");
    expect(save().disabled).toBe(false);

    await click(advancedHeader());
    const previewCallsBefore = vi.mocked(fetch).mock.calls.filter(([u]) => String(u).includes("/assistant/tasks/cron")).length;

    // Leading/trailing whitespace leaves the trimmed expression unchanged; Save must stay enabled without hanging on checking.
    await change(raw(), " 30 9 * * 1-5 ");
    expect(save().disabled).toBe(false);
    expect(document.body.textContent).not.toContain("Checking Cron");
    await flush(40);
    const previewCallsAfter = vi.mocked(fetch).mock.calls.filter(([u]) => String(u).includes("/assistant/tasks/cron")).length;
    expect(previewCallsAfter).toBe(previewCallsBefore);

    await click(save());
    await flush();
    expect(writes).toHaveLength(1);
    expect(writes[0].cron).toBe("30 9 * * 1-5");

    // On an invalid expression, whitespace-only edits must keep the validation error rather than switching to checking.
    await change(raw(), "bad 1 2 3 4");
    await flush(40);
    expect(editor().textContent).toContain("Invalid Cron expression");
    expect(save().disabled).toBe(true);

    await change(raw(), " bad 1 2 3 4 ");
    expect(editor().textContent).toContain("Invalid Cron expression");
    expect(document.body.textContent).not.toContain("Checking Cron");
    expect(save().disabled).toBe(true);
  });

  it("aborts in-flight preview, clears stale hub preview, and re-validates on credential owner switch", async () => {
    vi.useFakeTimers();
    setToken("cron-owner-a");
    interface Flight {
      owner: string;
      cron: string;
      aborted: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const flights: Flight[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const cron = url.searchParams.get("cron") ?? "";
      return new Promise<Response>((resolve, reject) => {
        const entry: Flight = { owner: credentialOwner(), cron, aborted: false, resolve, reject };
        init?.signal?.addEventListener("abort", () => {
          entry.aborted = true;
          reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        flights.push(entry);
      });
    }));

    const problems: string[] = [];
    await act(async () => {
      root.render(
        <CronScheduleFields
          cron="30 9 * * 1-5"
          zone="UTC"
          onChange={() => {}}
          onProblem={(p) => problems.push(p)}
        />,
      );
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(310);
    });
    expect(flights).toHaveLength(1);
    await act(async () => {
      flights[0]!.resolve(json({ cron: "30 9 * * 1-5", text: "Hub-A preview", timezone: "UTC", next_runs: ["2026-12-29T09:30:00Z"] }));
      await Promise.resolve();
    });

    await click(advancedHeader());
    expect(editor().textContent).toContain("Hub-A preview");

    // Start a zone change request on Hub A, then switch to Hub B before it resolves.
    await act(async () => {
      root.render(
        <CronScheduleFields
          cron="30 9 * * 1-5"
          zone="Asia/Tokyo"
          onChange={() => {}}
          onProblem={(p) => problems.push(p)}
        />,
      );
    });
    // Zone change must invalidate the cached UTC preview immediately before debounce fires.
    expect(editor().textContent).not.toContain("Hub-A preview");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(310);
    });
    expect(flights).toHaveLength(2);
    const flightA2 = flights[1]!;

    await act(async () => {
      setToken("cron-owner-b");
    });
    expect(flightA2.aborted).toBe(true);

    // Late resolution from Hub A must never populate Hub B's preview or clear Hub B's checking state.
    await act(async () => {
      flightA2.resolve(json({ cron: "30 9 * * 1-5", text: "Stale Hub-A Tokyo", timezone: "Asia/Tokyo", next_runs: [] }));
      await Promise.resolve();
    });
    expect(editor().textContent).not.toContain("Stale Hub-A Tokyo");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(310);
    });
    expect(flights).toHaveLength(3);
    expect(flights[2]!.owner).toBe(credentialOwner());
    await act(async () => {
      flights[2]!.resolve(json({ cron: "30 9 * * 1-5", text: "Hub-B preview", timezone: "Asia/Tokyo", next_runs: [] }));
      await Promise.resolve();
    });
    expect(editor().textContent).toContain("Hub-B preview");
    expect(problems.at(-1)).toBe("");
  });

  it("seeded MBT: fences Cron preview validation across edits, time clears, zone/owner switches, and unmount", async () => {
    vi.useFakeTimers();
    interface Flight {
      id: number;
      owner: string;
      ownerTag: string;
      zone: string;
      cron: string;
      settled: boolean;
      aborted: boolean;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }
    const flights: Flight[] = [];
    const ownerTags = new Map<string, string>();
    let currentZone = "UTC";
    let nextFlightId = 0;

    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      const cron = url.searchParams.get("cron") ?? "";
      const owner = credentialOwner();
      const ownerTag = ownerTags.get(owner) ?? "unk";
      const zone = currentZone;
      return new Promise<Response>((resolve, reject) => {
        const entry: Flight = {
          id: ++nextFlightId,
          owner,
          ownerTag,
          zone,
          cron,
          settled: false,
          aborted: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        init?.signal?.addEventListener("abort", () => {
          entry.aborted = true;
          // Half the flights reject immediately on abort; the other half stay pending to test late stale settlement fencing.
          if (entry.id % 2 === 1 && !entry.settled) entry.reject(new DOMException("aborted", "AbortError"));
        }, { once: true });
        flights.push(entry);
      });
    }));

    const stats = {
      timeClearedAndRestoredSame: 0,
      cronEdited: 0,
      zoneSwitched: 0,
      ownerSwitched: 0,
      unmounted: 0,
      abortedFlights: 0,
      staleResolved: 0,
      currentResolved: 0,
      currentRejected: 0,
      postUnmountProblems: 0,
    };

    const crons = ["30 9 * * 1-5", "0 10 * * 1-5", "15 14 * * *", "45 8 * * 1-5"];
    const zones = ["UTC", "Asia/Tokyo", "America/New_York"];

    for (const seed of [17, 43, 79, 109]) {
      const rng = createPrng(seed);
      flights.length = 0;
      ownerTags.clear();
      let ownerIdx = 0;
      let mounted = true;
      let currentCron = crons[0]!;
      currentZone = zones[0]!;
      let lastProblem = "";

      const renderField = async () => {
        await act(async () => {
          if (!mounted) {
            root.render(null);
            return;
          }
          root.render(
            <CronScheduleFields
              cron={currentCron}
              zone={currentZone}
              onChange={(next) => { currentCron = next; }}
              onProblem={(p) => {
                if (!mounted) stats.postUnmountProblems++;
                lastProblem = p;
              }}
            />,
          );
        });
      };

      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-cron-${tag}`));
        ownerTags.set(credentialOwner(), tag);
      };

      await switchOwner();
      await renderField();
      await click(advancedHeader());

      for (let step = 0; step < 80; step++) {
        const curOwner = credentialOwner();
        const curTag = ownerTags.get(curOwner)!;
        const pending = flights.filter((f) => !f.settled);

        if (mounted) {
          const text = editor().textContent ?? "";
          // Invariant: any rendered hub preview marker MUST belong to the active owner and zone.
          const marker = text.match(/PREVIEW\[([^|\]]+)\|([^\]]+)\]/);
          if (marker) {
            expect(marker[1]).toBe(curTag);
            expect(marker[2]).toBe(currentZone);
          }
        }

        const roll = rng.int(100);
        if (mounted && roll < 10) {
          // Clear time then re-enter the exact same time; must never get stuck in Choose a time.
          const timeEl = editor().querySelector<HTMLInputElement>('input[type="time"]');
          if (timeEl && timeEl.value) {
            const orig = timeEl.value;
            await change(timeEl, "");
            expect(timeEl.value).toBe("");
            expect(lastProblem).toContain("Choose a time.");
            await change(timeEl, orig);
            expect(timeEl.value).toBe(orig);
            expect(editor().textContent).not.toContain("Choose a time.");
            stats.timeClearedAndRestoredSame++;
          }
        } else if (mounted && roll < 22) {
          currentCron = rng.pick(crons.filter((c) => c !== currentCron));
          stats.cronEdited++;
          await renderField();
        } else if (roll < 30) {
          currentZone = rng.pick(zones.filter((z) => z !== currentZone));
          stats.zoneSwitched++;
          await renderField();
        } else if (roll < 38) {
          await switchOwner();
          stats.ownerSwitched++;
        } else if (roll < 44) {
          mounted = !mounted;
          if (!mounted) stats.unmounted++;
          await renderField();
          if (mounted && !advancedOpen()) await click(advancedHeader());
        } else if (roll < 68) {
          await act(async () => {
            await vi.advanceTimersByTimeAsync(310);
          });
        } else if (pending.length > 0) {
          const live = pending.filter((f) => !f.aborted && f.owner === curOwner && f.zone === currentZone && f.cron === currentCron.trim());
          const flight = live.length > 0 && rng.bool(0.7) ? rng.pick(live) : rng.pick(pending);
          const sameScope = mounted && !flight.aborted && flight.owner === curOwner && flight.zone === currentZone && flight.cron === currentCron.trim();
          if (rng.bool(0.6)) {
            await act(async () => {
              flight.resolve(json({
                cron: flight.cron,
                text: `PREVIEW[${flight.ownerTag}|${flight.zone}]`,
                timezone: flight.zone,
                next_runs: [],
              }));
              await Promise.resolve();
            });
            if (sameScope) stats.currentResolved++;
            else stats.staleResolved++;
          } else {
            await act(async () => {
              flight.reject(new Error(`cron-fail-${flight.id}`));
              await Promise.resolve();
            });
            if (sameScope) stats.currentRejected++;
            else stats.staleResolved++;
          }
        }
      }

      stats.abortedFlights += flights.filter((f) => f.aborted).length;
      for (const f of flights.filter((x) => !x.settled)) {
        await act(async () => {
          f.resolve(json({ cron: f.cron, text: "", timezone: f.zone, next_runs: [] }));
          await Promise.resolve();
        });
      }
    }

    expect(stats.postUnmountProblems).toBe(0);
    expect(stats.timeClearedAndRestoredSame).toBeGreaterThan(5);
    expect(stats.cronEdited).toBeGreaterThan(5);
    expect(stats.zoneSwitched).toBeGreaterThan(5);
    expect(stats.ownerSwitched).toBeGreaterThan(5);
    expect(stats.unmounted).toBeGreaterThan(2);
    expect(stats.abortedFlights).toBeGreaterThan(2);
    expect(stats.currentResolved).toBeGreaterThan(2);
    expect(stats.currentRejected).toBeGreaterThan(1);
    expect(stats.staleResolved).toBeGreaterThan(0);
  });
});
