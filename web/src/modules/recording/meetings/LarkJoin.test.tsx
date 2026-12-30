// @vitest-environment jsdom
// The Meetings page's Feishu meeting (docs/web/web.md "Meetings", Feishu meeting; lark-join.ts, LarkJoin.tsx): offered
// only on a hub that lists lark_meeting_join; the picker's calendar states (loading, the list, the one-tap grant,
// waiting for the owner to allow it, unavailable, empty, failed) and its number field; the main button; and the card
// that follows the join: joining, joined (the recording's page opens), waiting (read again every 15 seconds; Cancel stops
// it), and failed in the hub's words with what the hub says to offer (retryable, action), never what the page would read
// from the reason, and always a way to record with this device instead. Pages outside Persona are links, never a tab
// opened after an answer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { ApiError, clearTemporaryViewToken, setPairedToken, setTemporaryViewToken, setToken } from "../../../lib/api";
import { CREDENTIAL_EPOCH_KEY } from "../../../lib/credential-epoch";
import { clock } from "../../../lib/format";
import { oauthRedirectURI } from "../../../lib/lark-sync";
import { getState } from "../../../lib/store";
import type { LarkCalendarGrantRequest, LarkMeetingJoin, LarkUpcomingMeetings } from "../../../lib/lark-meeting-join-wire";

type Route = (body: Record<string, unknown> | undefined) => unknown;
const hub = vi.hoisted(() => ({ routes: new Map<string, Route>(), calls: [] as Array<{ method: string; path: string; body?: Record<string, unknown> }> }));
const nav = vi.hoisted(() => ({ to: [] as unknown[] }));
const toasts = vi.hoisted(() => [] as string[]);
const started = vi.hoisted(() => [] as unknown[][]);

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: vi.fn(async (path: string, init?: { method?: string; json?: Record<string, unknown> }) => {
    const method = init?.method ?? "GET";
    hub.calls.push({ method, path, body: init?.json });
    const route = hub.routes.get(`${method} ${path}`);
    if (route) {
      const out = await route(init?.json);
      if (out instanceof Error) throw out;
      return out;
    }
    if (path === "/assistant") return { meeting_transcription_ready: true };
    if (path === "/kb/recordings") return { items: [] };
    if (path === "/recordings") return { now: [] };
    return {};
  }),
}));
vi.mock("../../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../../lib/router")>()), navigate: (r: unknown) => void nav.to.push(r) }));
vi.mock("../../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../../ui/atoms")>()), toast: (text: string) => void toasts.push(text) }));
vi.mock("./recorder", async (orig) => ({
  ...(await orig<typeof import("./recorder")>()),
  startRecording: vi.fn(async (...args: unknown[]) => void started.push(args)),
}));

const { MeetingsPage } = await import("./MeetingsPage");
const { askCalendarGrant, cancelLark, joinLark, larkState, leaveLark, pollLark, readUpcoming, resetLarkForTest, retryLark, setPick, storeKeptLarkJoin } = await import("./lark-join");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (minutes: number) => new Date(Date.now() + minutes * 60_000).toISOString();
/** A refusal as the hub answers it: its status and {error, code} (LarkMeetingJoinError). */
const refusal = (status: number, code: string, error = `refused: ${code}`) => new ApiError(status, error, { error, code });
/** window.open, which nothing here may call: every outside page is a link. */
const opened = vi.hoisted(() => [] as unknown[][]);
const UPCOMING: LarkUpcomingMeetings = {
  calendar: "ready",
  events: [
    { event_id: "ev-1" as never, title: "Weekly sync", start: at(-10), end: at(50), meeting_no: "123456789", is_organizer: false, organizer_name: "Alex Doe", in_progress: true, private: false },
    { event_id: "ev-2" as never, title: "Planning", start: at(90), end: at(120), meeting_no: "987654321", is_organizer: true, in_progress: false, private: true },
  ],
};

let host: HTMLDivElement;
let root: Root;

const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector(sel) as T | null;
const qa = (sel: string) => [...document.querySelectorAll(sel)] as HTMLElement[];
const main = () => q<HTMLButtonElement>('[data-testid="meeting-start"]')!;
const flush = () => act(async () => {});

function answer(route: string, out: unknown | Route) {
  hub.routes.set(route, typeof out === "function" ? (out as Route) : () => out);
}

function hold(route: string) {
  let release!: (v: unknown) => void;
  hub.routes.set(route, () => new Promise((r) => (release = r)));
  return (v: unknown) => act(async () => release(v));
}

async function open({ feature = true, source = "lark" }: { feature?: boolean; source?: string } = {}) {
  Object.assign(getState(), { features: feature ? ["lark_meeting_join"] : [] });
  localStorage.setItem("persona.meetings.source", source);
  resetLarkForTest();
  await act(async () => root.render(<MeetingsPage />));
  await flush();
}

async function type(sel: string, value: string) {
  const input = q<HTMLInputElement>(sel)!;
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    set.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

const click = (sel: string) => act(async () => q(sel)!.click());

beforeEach(() => {
  localStorage.clear();
  setToken("tok-default");
  hub.routes.clear();
  hub.calls = [];
  nav.to = [];
  toasts.length = 0;
  started.length = 0;
  answer("GET /meetings/lark/upcoming", UPCOMING);
  opened.length = 0;
  vi.stubGlobal("open", (...args: unknown[]) => void opened.push(args));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  clearTemporaryViewToken();
  localStorage.clear();
  Object.assign(getState(), { features: [] });
});

describe("the Feishu meeting source", () => {
  it("is not offered by a hub without lark_meeting_join, even when it was the source last time", async () => {
    await open({ feature: false });
    expect(q('[data-testid="lark-picker"]')).toBeNull();
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
    await click('[data-testid="meeting-source"]');
    const rows = qa('[role="menuitemradio"]').map((r) => r.textContent ?? "");
    expect(rows.length).toBe(3);
    expect(rows.some((r) => r.includes(t("recording.meet_source_lark")))).toBe(false);
    expect(hub.calls.some((c) => c.path.startsWith("/meetings/lark"))).toBe(false);
  });

  it("is offered beside the sound sources; choosing it shows the picker and turns the main button into Let Persona join", async () => {
    await open({ source: "mic" });
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
    await click('[data-testid="meeting-source"]');
    const lark = qa('[role="menuitemradio"]').find((r) => r.textContent?.includes(t("recording.meet_source_lark")))!;
    expect(lark).toBeTruthy();
    await act(async () => lark.click());
    await flush();
    expect(localStorage.getItem("persona.meetings.source")).toBe("lark");
    expect(q('[data-testid="lark-picker"]')).not.toBeNull();
    expect(main().textContent).toBe(t("recording.meet_lark_join"));
    expect(main().disabled).toBe(true);
    // nothing is recorded here: no transcription choice, the bot's words instead of the privacy line
    expect(host.textContent).toContain(t("recording.meet_lark_info"));
    expect(host.textContent).not.toContain(t("recording.meet_hub_privacy"));
  });

  it("goes when the hub answers that its bot can't join meetings, or not for this device", async () => {
    answer("GET /meetings/lark/upcoming", refusal(409, "lark_meeting_join_off"));
    await open();
    expect(q('[data-testid="lark-picker"]')).toBeNull();
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));

    act(() => root.unmount());
    root = createRoot(host);
    answer("GET /meetings/lark/upcoming", refusal(403, "forbidden"));
    await open();
    expect(q('[data-testid="lark-picker"]')).toBeNull();
  });
});

describe("the picker", () => {
  it("says it is loading the meetings until the hub answers", async () => {
    const release = hold("GET /meetings/lark/upcoming");
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");
    expect(q('[data-testid="lark-calendar"] [role="status"]')?.textContent).toContain(t("recording.meet_lark_loading"));
    await release(UPCOMING);
    expect(qa('[data-testid="lark-event"]')).toHaveLength(2);
  });

  it("lists the upcoming meetings with their times, the one going on, who organizes it and which are private; picking one enables the join", async () => {
    await open();
    expect(q('[data-testid="lark-calendar"] h3')?.textContent).toBe(t("recording.meet_lark_upcoming"));
    const rows = qa('[data-testid="lark-event"]');
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("Weekly sync");
    // the app's own clock: a time today, with its date when not today
    expect(rows[0].textContent).toContain(clock(UPCOMING.events[0].start));
    expect(rows[1].textContent).toContain(clock(UPCOMING.events[1].end));
    expect(rows[0].querySelector('[data-testid="lark-event-now"]')?.textContent).toBe(t("recording.meet_lark_in_progress"));
    expect(rows[0].textContent).toContain(t("recording.meet_lark_organizer", { name: "Alex Doe" }));
    expect(rows[0].querySelector('[role="img"]')).toBeNull();
    expect(rows[1].querySelector('[data-testid="lark-event-now"]')).toBeNull();
    expect(rows[1].textContent).not.toContain(t("recording.meet_lark_organizer", { name: "" }).trim());
    expect(rows[1].querySelector('[role="img"]')?.getAttribute("aria-label")).toBe(t("recording.meet_lark_private"));

    await act(async () => rows[0].click());
    expect(rows[0].getAttribute("aria-pressed")).toBe("true");
    expect(main().disabled).toBe(false);
    // nothing to name here: the hub names the bot's recording after the event
    expect(q(`input[aria-label="${t("recording.meet_meeting_name")}"]`)).toBeNull();

    // typing a number lets go of the row, and picking a row clears the number
    await type('[data-testid="lark-number"]', "4");
    expect(rows[0].getAttribute("aria-pressed")).toBe("false");
    await act(async () => rows[1].click());
    expect(q<HTMLInputElement>('[data-testid="lark-number"]')!.value).toBe("");
  });

  it("offers the one-tap calendar grant: Allow gets Feishu's page as a link to tap, then the meetings are read every 5 seconds until it is allowed", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [] });
    answer("POST /meetings/lark/calendar-grant", { link: "https://accounts.example.com/authorize?code=ABCD" });
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("needs_grant");
    expect(q('[data-testid="lark-grant"]')?.textContent).toContain(t("recording.meet_lark_grant_title"));
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [], grant_pending: true, grant_link: "https://accounts.example.com/authorize?code=ABCD" });
    await click('[data-testid="lark-grant-allow"]');
    await flush();
    const wantReq: LarkCalendarGrantRequest = { redirect_uri: oauthRedirectURI() };
    const emptyReq: LarkCalendarGrantRequest = {};
    expect(JSON.parse(JSON.stringify(emptyReq))).toEqual({});
    expect(hub.calls.find((c) => c.method === "POST" && c.path === "/meetings/lark/calendar-grant")?.body).toEqual(wantReq);
    // nothing opened behind the owner's back once the answer came: a link they tap
    expect(opened).toEqual([]);
    const link = q<HTMLAnchorElement>('a[data-testid="lark-grant-open"]')!;
    expect(link.getAttribute("href")).toBe("https://accounts.example.com/authorize?code=ABCD");
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    expect(link.textContent).toBe(t("recording.meet_lark_grant_open"));
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("grant_pending");
    expect(q('[data-testid="lark-grant"]')?.textContent).toContain(t("recording.meet_lark_grant_pending_title"));
    await act(async () => link.click());
    expect(q('[data-testid="lark-grant-open"]')?.textContent).toBe(t("recording.meet_lark_grant_open_again"));
    const reads = () => hub.calls.filter((c) => c.path === "/meetings/lark/upcoming").length;
    const before = reads();
    await act(async () => vi.advanceTimersByTime(5_000));
    await flush();
    expect(reads()).toBe(before + 1);
    answer("GET /meetings/lark/upcoming", UPCOMING);
    await act(async () => vi.advanceTimersByTime(5_000));
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(2);
    const settled = reads();
    await act(async () => vi.advanceTimersByTime(20_000));
    expect(reads()).toBe(settled);
  });

  it("shows manual callback URL setup instead of a ready-to-use link when mode is manual", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [] });
    answer("POST /meetings/lark/calendar-grant", new ApiError(503, "Add callback URL first", {
      code: "lark_calendar_grant_unavailable",
      error: "Add callback URL first",
      manual: true,
      redirect_uri: "http://192.168.1.20:18660/lark-oauth",
      console_url: "https://open.feishu.cn/app/cli_test/safe",
      authorize_url: "https://accounts.feishu.cn/open-apis/authen/v1/authorize?state=s1",
    }));
    await open();
    await click('[data-testid="lark-grant-allow"]');
    await flush();
    expect(q('[data-testid="lark-grant-open"]')).toBeNull();
    expect(q('[data-testid="lark-grant-manual"]')).not.toBeNull();
    expect(q('[data-testid="meetings-grant-manual-redirect"]')?.textContent).toBe("http://192.168.1.20:18660/lark-oauth");
    expect(q<HTMLAnchorElement>('a[data-testid="meetings-grant-manual-console"]')?.href).toBe("https://open.feishu.cn/app/cli_test/safe");
    expect(q('[data-testid="meetings-grant-manual-refresh"]')).not.toBeNull();

    await act(async () => vi.advanceTimersByTime(10 * 60_000 + 1_000));
    await flush();
    expect(q('[data-testid="lark-grant-manual"]')).toBeNull();
    expect(q('[data-testid="lark-grant-allow"]')).not.toBeNull();
  });

  it("waits for the owner when the hub says a grant is open (a reload, another tab): its page comes with the meetings, and no other is asked for", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [], grant_pending: true, grant_link: "https://accounts.example.com/authorize?code=ABCD" });
    await open();
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("grant_pending");
    expect(q('[data-testid="lark-grant-allow"]')).toBeNull();
    expect(q('[data-testid="lark-grant"] [role="status"]')?.textContent).toContain(t("recording.meet_lark_grant_pending_title"));
    expect(q<HTMLAnchorElement>('a[data-testid="lark-grant-open"]')?.getAttribute("href")).toBe("https://accounts.example.com/authorize?code=ABCD");
    // read again while it shows, never asking for another authorization: near its end that would start a new one and
    // stop the one the owner may be on
    const reads = () => hub.calls.filter((c) => c.path === "/meetings/lark/upcoming").length;
    const before = reads();
    await act(async () => vi.advanceTimersByTime(15_000));
    await flush();
    expect(reads()).toBeGreaterThan(before);
    expect(hub.calls.filter((c) => c.method === "POST" && c.path === "/meetings/lark/calendar-grant")).toHaveLength(0);
    expect(opened).toEqual([]);
  });

  it("reads a grant said to be open without a page it can open as none open: Allow asks for one", async () => {
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [], grant_pending: true, grant_link: "javascript:alert(1)" });
    await open();
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("needs_grant");
    expect(q('[data-testid="lark-grant-allow"]')).not.toBeNull();
    expect(q('a[data-testid="lark-grant-open"]')).toBeNull();
    expect(hub.calls.filter((c) => c.method === "POST" && c.path === "/meetings/lark/calendar-grant")).toHaveLength(0);
  });

  it("asks for the number when the calendar can't be read, and when the hub doesn't offer the grant", async () => {
    answer("GET /meetings/lark/upcoming", { calendar: "unavailable", events: [] });
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("unavailable");
    expect(q('[data-testid="lark-calendar"]')?.textContent).toBe(t("recording.meet_lark_unavailable"));
    expect(q('[data-testid="lark-number"]')).not.toBeNull();

    act(() => root.unmount());
    root = createRoot(host);
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [] });
    answer("POST /meetings/lark/calendar-grant", refusal(503, "lark_calendar_grant_unavailable"));
    await open();
    await click('[data-testid="lark-grant-allow"]');
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("unavailable");
  });

  it("says when there is no meeting in the next 12 hours", async () => {
    answer("GET /meetings/lark/upcoming", { calendar: "ready", events: [] });
    await open();
    expect(q('[data-testid="lark-calendar-empty"]')?.textContent).toBe(t("recording.meet_lark_empty"));
  });

  it("says quietly when the meetings couldn't be read, with Retry, and a typed number still works", async () => {
    answer("GET /meetings/lark/upcoming", refusal(502, "lark_calendar_failed"));
    await open();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("failed");
    expect(q('[data-testid="lark-calendar"]')?.textContent).toContain(t("recording.meet_lark_load_failed"));
    await type('[data-testid="lark-number"]', "123456789");
    expect(main().disabled).toBe(false);
    answer("GET /meetings/lark/upcoming", UPCOMING);
    await click('[data-testid="lark-calendar-retry"]');
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(2);
  });

  it("shows the number in threes, takes a pasted meeting link, and says so once a wrong one is left", async () => {
    await open();
    const field = () => q<HTMLInputElement>('[data-testid="lark-number"]')!;
    await type('[data-testid="lark-number"]', "123456789");
    expect(field().value).toBe("123 456 789");
    expect(main().disabled).toBe(false);
    await type('[data-testid="lark-number"]', "https://vc.feishu.cn/j/987654321");
    expect(field().value).toBe("987 654 321");
    expect(main().disabled).toBe(false);
    await type('[data-testid="lark-number"]', "12345");
    expect(main().disabled).toBe(true);
    expect(field().getAttribute("aria-invalid")).toBeNull();
    await act(async () => field().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
    expect(field().getAttribute("aria-invalid")).toBe("true");
    expect(q('[role="alert"]')?.textContent).toBe(t("recording.meet_lark_number_invalid"));
  });
});

describe("joining", () => {
  it("says Persona is joining at once, then that it is in the meeting, and opens its recording", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const release = hold("POST /meetings/lark/join");
    await open();
    await act(async () => qa('[data-testid="lark-event"]')[0].click());
    await act(async () => main().click());
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joining");
    expect(q('[data-testid="lark-join"]')?.textContent).toContain(t("recording.meet_lark_joining"));
    expect(hub.calls.find((c) => c.method === "POST")?.body).toEqual({ meeting_no: "123456789", event_id: "ev-1" });
    // nothing records in this browser
    expect(started).toHaveLength(0);
    await release({ recording_id: "rec-bot", state: "joined" });
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joined");
    expect(q('[data-testid="lark-join"]')?.textContent).toContain(t("recording.meet_lark_joined"));
    expect(q('[data-testid="lark-open"]')).not.toBeNull();
    await act(async () => vi.advanceTimersByTime(1_500));
    expect(nav.to).toEqual(["/kb/recordings/rec-bot"]);
    expect(q('[data-testid="lark-join"]')).toBeNull();
  });

  it("sends a typed number's digits with its password", async () => {
    answer("POST /meetings/lark/join", { recording_id: "rec-bot", state: "joined" });
    await open();
    await type('[data-testid="lark-number"]', "123-456-789");
    await click('[data-testid="lark-password-toggle"]');
    expect(q<HTMLInputElement>('[data-testid="lark-password"]')?.type).toBe("password");
    await type('[data-testid="lark-password"]', " 2468 ");
    await act(async () => main().click());
    expect(hub.calls.find((c) => c.method === "POST")?.body).toEqual({ meeting_no: "123456789", password: "2468" });
  });

  it("waits for a meeting that hasn't started, reads it again every 15 seconds, and Cancel stops the wait", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const giveUp = at(60);
    answer("POST /meetings/lark/join", { recording_id: "rec-wait", state: "waiting", reason: "not_started", message: "The meeting hasn't started yet (hub).", give_up_at: giveUp });
    answer("GET /meetings/lark/join/rec-wait", { recording_id: "rec-wait", state: "waiting", reason: "not_started", give_up_at: giveUp });
    answer("POST /recordings/rec-wait/stop", { state: "ended" });
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await act(async () => main().click());
    await flush();
    const card = () => q('[data-testid="lark-join"]');
    expect(card()?.getAttribute("data-phase")).toBe("waiting");
    expect(card()?.textContent).toContain("The meeting hasn't started yet (hub).");
    const d = new Date(giveUp);
    expect(card()?.textContent).toContain(`${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`);
    expect(JSON.parse(localStorage.getItem("persona.meetings.lark_join") ?? "{}").recording_id).toBe("rec-wait");
    const polls = () => hub.calls.filter((c) => c.path === "/meetings/lark/join/rec-wait").length;
    expect(polls()).toBe(0);
    await act(async () => vi.advanceTimersByTime(15_000));
    await flush();
    expect(polls()).toBe(1);
    // the hub gave no words this time: the page's own
    expect(card()?.textContent).toContain(t("recording.meet_lark_waiting"));
    await click('[data-testid="lark-cancel"]');
    await flush();
    expect(hub.calls.some((c) => c.method === "POST" && c.path === "/recordings/rec-wait/stop")).toBe(true);
    expect(card()).toBeNull();
    expect(q<HTMLInputElement>('[data-testid="lark-number"]')?.value).toBe("123 456 789");
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();
  });

  it("shows a wait kept from before a reload and reads it at once; a 404 means the hub no longer tracks it", async () => {
    setToken("tok-reload-owner");
    storeKeptLarkJoin({ request: { meeting_no: "123456789" }, title: "Weekly sync", recording_id: "rec-kept" });
    answer("GET /meetings/lark/join/rec-kept", refusal(404, "join_not_found"));
    Object.assign(getState(), { features: ["lark_meeting_join"] });
    resetLarkForTest();
    await act(async () => root.render(<MeetingsPage />));
    expect(hub.calls.some((c) => c.path === "/meetings/lark/join/rec-kept")).toBe(true);
    await flush();
    expect(q('[data-testid="lark-join"]')).toBeNull();
    expect(q('[data-testid="meeting-quick-start"]')).not.toBeNull();
  });

  it("goes on into the meeting when a waiting join is read as joined", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    answer("POST /meetings/lark/join", { recording_id: "rec-wait", state: "waiting", reason: "not_started" });
    answer("GET /meetings/lark/join/rec-wait", { recording_id: "rec-wait", state: "joined" });
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await act(async () => main().click());
    await flush();
    await act(async () => vi.advanceTimersByTime(15_000));
    await flush();
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joined");
    await act(async () => vi.advanceTimersByTime(1_500));
    expect(nav.to).toEqual(["/kb/recordings/rec-wait"]);
  });

  it("says in the number field when the hub refuses the number", async () => {
    answer("POST /meetings/lark/join", refusal(400, "invalid_meeting_no"));
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await act(async () => main().click());
    await flush();
    expect(q('[data-testid="lark-join"]')).toBeNull();
    expect(q('[data-testid="lark-number"]')?.getAttribute("aria-invalid")).toBe("true");
  });
});

describe("a join that failed", () => {
  async function fail(join: Partial<LarkMeetingJoin> | Record<string, unknown> | Error) {
    answer("POST /meetings/lark/join", join);
    await open();
    await act(async () => qa('[data-testid="lark-event"]')[0].click());
    await act(async () => main().click());
    await flush();
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("failed");
  }

  it("shows the hub's words, Try again when it says the join may be sent again, and a way to record here instead", async () => {
    const message = "This meeting doesn't allow AI assistants. Ask the host to turn it on.";
    await fail({ state: "failed", reason: "agents_not_allowed", message, retryable: true, action: "none" });
    expect(q('[data-testid="lark-message"]')?.textContent).toBe(message);
    expect(q('[data-testid="lark-retry"]')).not.toBeNull();
    expect(q('[data-testid="lark-record-here"]')?.textContent).toBe(t("recording.meet_lark_record_here"));
    expect(q('[data-testid="lark-permissions"]')).toBeNull();
    expect(q('[data-testid="lark-retry-password"]')).toBeNull();
    answer("POST /meetings/lark/join", { recording_id: "rec-bot", state: "joined" });
    await click('[data-testid="lark-retry"]');
    await flush();
    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("joined");
    expect(hub.calls.filter((c) => c.path === "/meetings/lark/join")).toHaveLength(2);
  });

  it("asks for the password when the hub's action says so, in a password field, and tries again with it", async () => {
    await fail({ state: "failed", reason: "password_required", message: "This meeting needs a password.", retryable: true, action: "password" });
    const field = q<HTMLInputElement>('[data-testid="lark-retry-password"]')!;
    expect(field.type).toBe("password");
    expect(field.getAttribute("autocomplete")).toBe("off");
    expect(q<HTMLButtonElement>('[data-testid="lark-retry"]')?.disabled).toBe(true);
    await type('[data-testid="lark-retry-password"]', "2468");
    answer("POST /meetings/lark/join", { recording_id: "rec-bot", state: "joined" });
    await click('[data-testid="lark-retry"]');
    expect(hub.calls.filter((c) => c.path === "/meetings/lark/join").at(-1)?.body).toEqual({ meeting_no: "123456789", event_id: "ev-1", password: "2468" });
  });

  it("offers what the hub says, not what the reason would suggest", async () => {
    // a password reason with neither a retry nor the password action: nothing but the words and the ways out
    await fail({ state: "failed", reason: "password_required", message: "Ask the organizer.", retryable: false, action: "none" });
    expect(q('[data-testid="lark-retry-password"]')).toBeNull();
    expect(q('[data-testid="lark-retry"]')).toBeNull();
    expect(q('[data-testid="lark-back"]')).not.toBeNull();
    expect(q('[data-testid="lark-record-here"]')).not.toBeNull();
  });

  it("offers Enable meeting permissions when the hub's action says so, and Feishu's apply page as a link to tap", async () => {
    answer("POST /bots/feishu/meetings/configure", { ok: false, configured: false, published: false, reason: "Apply for the meeting scopes.", apply_url: "https://open.example.com/apply?scopes=vc" });
    await fail({ state: "failed", reason: "no_permission", message: "The Feishu bot doesn't have permission to join meetings yet.", retryable: true, action: "enable_permissions" });
    expect(q('[data-testid="lark-permissions"]')?.textContent).toBe(t("settings-feishubot.meetings_configure_button"));
    await click('[data-testid="lark-permissions"]');
    await flush();
    expect(hub.calls.some((c) => c.method === "POST" && c.path === "/bots/feishu/meetings/configure")).toBe(true);
    expect(opened).toEqual([]);
    const link = q<HTMLAnchorElement>('a[data-testid="lark-permissions-link"]')!;
    expect(link.getAttribute("href")).toBe("https://open.example.com/apply?scopes=vc");
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    expect(link.textContent).toBe(t("settings-feishubot.meetings_configure_apply"));
    expect(q('[data-testid="lark-permissions-words"]')?.textContent).toBe("Apply for the meeting scopes.");
    expect(q('[data-testid="lark-retry"]')).not.toBeNull();
  });

  it("says it when the permissions were enabled", async () => {
    answer("POST /bots/feishu/meetings/configure", { ok: true, configured: true, published: true });
    await fail({ state: "failed", reason: "no_permission", retryable: true, action: "enable_permissions" });
    await click('[data-testid="lark-permissions"]');
    await flush();
    expect(toasts).toEqual([t("settings-feishubot.meetings_configure_ok")]);
    expect(q('[data-testid="lark-permissions-link"]')).toBeNull();
  });

  it("offers no second try when the hub says none, and survives a state, a reason and an action it doesn't know", async () => {
    await fail({ state: "failed", reason: "meeting_not_found", message: "Feishu found no meeting with this number.", action: "none" });
    expect(q('[data-testid="lark-retry"]')).toBeNull();
    expect(q('[data-testid="lark-back"]')).not.toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    await fail({ state: "parked", reason: "new_reason", action: "dance", retryable: true });
    expect(q('[data-testid="lark-message"]')?.textContent).toBe(t("recording.meet_lark_failed"));
    expect(q('[data-testid="lark-retry"]')).not.toBeNull();
    expect(q('[data-testid="lark-retry-password"]')).toBeNull();
    expect(q('[data-testid="lark-permissions"]')).toBeNull();
  });

  it("records with this device instead: the microphone, named after the meeting", async () => {
    localStorage.setItem("persona.meetings.consented.hub", "1");
    await fail({ state: "failed", reason: "agents_not_allowed", retryable: true, action: "none" });
    await click('[data-testid="lark-record-here"]');
    await flush();
    expect(started).toEqual([["mic", "Weekly sync", "hub"]]);
    expect(q('[data-testid="lark-join"]')).toBeNull();
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
    expect(q<HTMLInputElement>(`input[aria-label="${t("recording.meet_meeting_name")}"]`)?.value).toBe("Weekly sync");
  });

  it("goes back to the picker with Choose another meeting", async () => {
    await fail({ state: "failed", reason: "meeting_unavailable", action: "none" });
    await click('[data-testid="lark-back"]');
    expect(q('[data-testid="lark-picker"]')).not.toBeNull();
    expect(qa('[data-testid="lark-event"]')[0].getAttribute("aria-pressed")).toBe("true");
  });

  it("says, in the hub's words, that this device may not ask, offers no retry, and the option goes", async () => {
    await fail(refusal(403, "forbidden", "Only your own signed-in devices can send Persona into a meeting."));
    expect(q('[data-testid="lark-message"]')?.textContent).toBe("Only your own signed-in devices can send Persona into a meeting.");
    expect(q('[data-testid="lark-retry"]')).toBeNull();
    expect(q('[data-testid="lark-record-here"]')).not.toBeNull();
    await click('[data-testid="lark-back"]');
    expect(q('[data-testid="lark-picker"]')).toBeNull();
    expect(main().textContent).toBe(t("recording.meet_start_meeting"));
  });

  it("offers to send it again when no answer came at all", async () => {
    await fail(new Error("network down"));
    expect(q('[data-testid="lark-message"]')?.textContent).toBe(t("recording.meet_lark_failed"));
    expect(q('[data-testid="lark-retry"]')).not.toBeNull();
  });

  it("deduplicates rapid Enable permissions clicks and suppresses toasts after unmount", async () => {
    const release = hold("POST /bots/feishu/meetings/configure");
    await fail({ state: "failed", reason: "no_permission", retryable: true, action: "enable_permissions" });
    const btn = q<HTMLButtonElement>('[data-testid="lark-permissions"]')!;
    // Rapid synchronous double-click before React re-renders disabled/busy state.
    await act(async () => {
      btn.click();
      btn.click();
    });
    expect(hub.calls.filter((c) => c.method === "POST" && c.path === "/bots/feishu/meetings/configure")).toHaveLength(1);
    // Unmount before the request settles; late response must not fire a toast.
    act(() => root.unmount());
    await release({ ok: true, configured: true, published: true });
    expect(toasts).toEqual([]);
  });
});

describe("calendar grant and upcoming read races", () => {
  it("does not let an in-flight upcoming read revert a freshly granted link or clobber a newer read on error", async () => {
    let callIdx = 0;
    const resolvers: Array<{ resolve: (v: unknown) => void; reject: (e: unknown) => void }> = [];
    hub.routes.set("GET /meetings/lark/upcoming", () => new Promise((resolve, reject) => {
      callIdx++;
      resolvers.push({ resolve, reject });
    }));
    answer("POST /meetings/lark/calendar-grant", { link: "https://accounts.example.com/authorize?code=FRESH" });

    await open();
    expect(callIdx).toBe(1);
    // First read finishes with needs_grant.
    await act(async () => resolvers[0].resolve({ calendar: "needs_grant", events: [] }));
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("needs_grant");

    // Visibility refresh starts a quiet read (#2) while user clicks Allow.
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(callIdx).toBe(2);

    await click('[data-testid="lark-grant-allow"]');
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("grant_pending");
    expect(q<HTMLAnchorElement>('a[data-testid="lark-grant-open"]')?.getAttribute("href")).toBe("https://accounts.example.com/authorize?code=FRESH");

    // In-flight pre-grant read (#2) resolves with old grant_pending: false; must not revert grant_pending!
    await act(async () => resolvers[1].resolve({ calendar: "needs_grant", events: [], grant_pending: false }));
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("grant_pending");
    expect(q<HTMLAnchorElement>('a[data-testid="lark-grant-open"]')?.getAttribute("href")).toBe("https://accounts.example.com/authorize?code=FRESH");
  });

  it("deduplicates rapid Allow clicks and suppresses grant failure toasts after unmount", async () => {
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [] });
    const releaseGrant = hold("POST /meetings/lark/calendar-grant");
    await open();

    const btn = q<HTMLButtonElement>('[data-testid="lark-grant-allow"]')!;
    await act(async () => {
      btn.click();
      btn.click();
    });
    expect(hub.calls.filter((c) => c.method === "POST" && c.path === "/meetings/lark/calendar-grant")).toHaveLength(1);

    // Unmount before grant fails; late error must not surface a toast.
    act(() => root.unmount());
    await releaseGrant(new Error("network lost"));
    expect(toasts).toEqual([]);
  });
});

describe("credential isolation", () => {
  it("binds persisted waiting joins to a non-secret owner fingerprint and purges legacy unscoped records", async () => {
    setToken("tok-secret-owner-a");
    resetLarkForTest();
    answer("POST /meetings/lark/join", { recording_id: "rec-owner-a", state: "waiting", reason: "not_started" });
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await click('[data-testid="lark-password-toggle"]');
    await type('[data-testid="lark-password"]', "pass-owner-a");
    await act(async () => main().click());
    await flush();

    const rawStored = localStorage.getItem("persona.meetings.lark_join") ?? "";
    expect(rawStored).toContain("rec-owner-a");
    expect(rawStored).not.toContain("tok-secret-owner-a");
    expect(rawStored).not.toContain("pass-owner-a");
    const parsed = JSON.parse(rawStored) as Record<string, unknown>;
    expect(typeof parsed.owner).toBe("string");
    expect((parsed.owner as string).length).toBeGreaterThan(0);

    // Unscoped legacy record without owner fingerprint must fail closed and be removed from storage.
    localStorage.setItem(
      "persona.meetings.lark_join",
      JSON.stringify({ request: { meeting_no: "123456789" }, title: "Legacy Sync", recording_id: "rec-legacy" }),
    );
    resetLarkForTest();
    expect(larkState().join).toBeNull();
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();
  });

  it("clears waiting card, in-memory password, storage, and in-flight requests on account switch or sign-out", async () => {
    setToken("tok-account-a");
    resetLarkForTest();
    answer("POST /meetings/lark/join", { recording_id: "rec-account-a", state: "waiting", reason: "not_started" });
    await open();
    await type('[data-testid="lark-number"]', "123456789");
    await click('[data-testid="lark-password-toggle"]');
    await type('[data-testid="lark-password"]', "secret-meeting-pass");
    await act(async () => main().click());
    await flush();

    expect(q('[data-testid="lark-join"]')?.getAttribute("data-phase")).toBe("waiting");
    expect(larkState().pick.password).toBe("secret-meeting-pass");
    expect(localStorage.getItem("persona.meetings.lark_join")).toContain("rec-account-a");

    const releasePoll = hold("GET /meetings/lark/join/rec-account-a");
    const pollPromise = pollLark();

    const releaseUpcoming = hold("GET /meetings/lark/upcoming");
    const upcomingPromise = readUpcoming();
    answer("GET /meetings/lark/upcoming", UPCOMING);

    const releaseGrantA = hold("POST /meetings/lark/calendar-grant");
    const grantAPromise = askCalendarGrant();

    // Switch to Account B while Account A has a waiting join, password, and in-flight requests.
    await act(async () => setToken("tok-account-b"));
    await flush();

    expect(larkState().join).toBeNull();
    expect(larkState().pick.password).toBe("");
    expect(larkState().pick.number).toBe("");
    expect(larkState().off).toBe(false);
    expect(q('[data-testid="lark-join"]')).toBeNull();
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();

    // Account B can start its own calendar grant immediately without being blocked by Account A's grantInFlight lock.
    const releaseGrantB = hold("POST /meetings/lark/calendar-grant");
    const grantBPromise = askCalendarGrant();

    // Account A's in-flight responses settle late: must be dropped and must not pollute Account B or release grantB's lock.
    await releasePoll({ recording_id: "rec-account-a", state: "waiting", message: "Still waiting for A" });
    await pollPromise;
    await releaseUpcoming(refusal(409, "lark_meeting_join_off"));
    expect(await upcomingPromise).toBeNull();
    await releaseGrantA({ link: "https://accounts.example.com/grant-stale-a" });
    expect(await grantAPromise).toBeNull();

    expect(larkState().join).toBeNull();
    expect(larkState().off).toBe(false);
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();

    // Duplicate click under Account B is still deduplicated while grantB is in flight.
    expect(await askCalendarGrant()).toBeNull();
    await releaseGrantB({ link: "https://accounts.example.com/grant-fresh-b" });
    expect(await grantBPromise).toBe("https://accounts.example.com/grant-fresh-b");
  });

  it("fences in-flight cancelLark and joinLark across sign-out and temporary read-only view session transitions", async () => {
    setToken("tok-primary");
    resetLarkForTest();
    answer("POST /meetings/lark/join", { recording_id: "rec-primary", state: "waiting", reason: "not_started" });
    await joinLark({ meeting_no: "123456789" }, "Primary Review");
    expect(larkState().join?.recordingId).toBe("rec-primary");

    const releaseCancel = hold("POST /recordings/rec-primary/stop");
    const cancelPromise = cancelLark();
    expect(larkState().join?.cancelling).toBe(true);

    // Sign out and enter a temporary read-only view session.
    setToken("");
    expect(larkState().join).toBeNull();
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();

    setTemporaryViewToken("jv_readonly_first");
    setPick({ number: "987 654 321", password: "view-secret" });
    const releaseJoinView = hold("POST /meetings/lark/join");
    const joinViewPromise = joinLark({ meeting_no: "987654321" }, "View Session Meeting");
    expect(larkState().join?.phase).toBe("joining");

    // Exit temporary read-only view session.
    clearTemporaryViewToken();
    expect(larkState().join).toBeNull();
    expect(larkState().pick.password).toBe("");

    // Late settlements from prior scopes must not restore stale join cards or flip off.
    await releaseCancel(new Error("stop failed"));
    await cancelPromise;
    await releaseJoinView({ recording_id: "rec-view", state: "waiting" });
    await joinViewPromise;
    expect(larkState().join).toBeNull();
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();
  });

  it("resets on cross-tab storage event and blocks stale poll, cancel, retry, and leave before storage event arrives", async () => {
    setToken("tok-tab-a");
    resetLarkForTest();
    answer("POST /meetings/lark/join", { recording_id: "rec-tab-a", state: "waiting", reason: "not_started" });
    await joinLark({ meeting_no: "123456789" }, "Tab A Standup");
    setPick({ password: "tab-a-password" });
    expect(larkState().join?.recordingId).toBe("rec-tab-a");

    // Another tab switches credentials and triggers a storage event.
    localStorage.setItem("persona.token", "tok-tab-b");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "tok-tab-b", storageArea: localStorage }));

    expect(larkState().join).toBeNull();
    expect(larkState().pick.password).toBe("");
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();

    // Tab B starts a waiting join, then another tab writes tok-tab-c before any storage event fires.
    answer("POST /meetings/lark/join", { recording_id: "rec-tab-b", state: "waiting", reason: "not_started" });
    await joinLark({ meeting_no: "222333444" }, "Tab B Sync");
    expect(larkState().join?.recordingId).toBe("rec-tab-b");

    const callsBefore = hub.calls.length;
    localStorage.setItem("persona.token", "tok-tab-c");

    // Stale pollLark / cancelLark / retryLark / leaveLark must detect the owner change and send zero requests for rec-tab-b.
    await pollLark();
    expect(await cancelLark()).toBe(true);
    await retryLark("stale-pw");
    leaveLark();

    expect(hub.calls.length).toBe(callsBefore);
    expect(larkState().join).toBeNull();
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();
  });

  it("resets waiting join, password, storage, and grant lock on forced same-token setPairedToken when epoch storage is blocked", async () => {
    setToken("tok-repair-same");
    resetLarkForTest();
    answer("POST /meetings/lark/join", { recording_id: "rec-same-tok", state: "waiting", reason: "not_started" });
    await joinLark({ meeting_no: "123456789" }, "Same Token Sync");
    setPick({ password: "same-token-password" });
    expect(larkState().join?.recordingId).toBe("rec-same-tok");
    expect(localStorage.getItem("persona.meetings.lark_join")).toContain("rec-same-tok");

    const releaseGrantA = hold("POST /meetings/lark/calendar-grant");
    const grantAPromise = askCalendarGrant();

    // Block persona.credentialEpoch writes so setPairedToken falls back to in-memory owner retirement.
    const origSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === CREDENTIAL_EPOCH_KEY) throw new DOMException("blocked", "SecurityError");
      return origSetItem.call(this, k, v);
    });
    try {
      setPairedToken("tok-repair-same");
    } finally {
      setItemSpy.mockRestore();
    }

    expect(larkState().join).toBeNull();
    expect(larkState().pick.password).toBe("");
    expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();

    // New owner can immediately start its own calendar grant; retired grant settling must not release its lock.
    const releaseGrantB = hold("POST /meetings/lark/calendar-grant");
    const grantBPromise = askCalendarGrant();
    await releaseGrantA({ link: "https://accounts.example.com/grant-retired" });
    expect(await grantAPromise).toBeNull();
    expect(await askCalendarGrant()).toBeNull();

    await releaseGrantB({ link: "https://accounts.example.com/grant-active" });
    expect(await grantBPromise).toBe("https://accounts.example.com/grant-active");
  });

  it("hydrates an incoming owner's waiting join written by another tab without cancelling it on stale actions", async () => {
    setToken("tok-cross-owner-a");
    resetLarkForTest();
    answer("POST /meetings/lark/join", { recording_id: "rec-cross-a", state: "waiting", reason: "not_started" });
    await joinLark({ meeting_no: "123456789" }, "Owner A Meeting");
    expect(larkState().join?.recordingId).toBe("rec-cross-a");

    // Another tab switches to Owner B and writes Owner B's waiting join before storage event arrives.
    localStorage.setItem("persona.token", "tok-cross-owner-b");
    storeKeptLarkJoin({ request: { meeting_no: "987654321" }, title: "Owner B Tab Meeting", recording_id: "rec-cross-b" });

    const callsBefore = hub.calls.length;
    expect(await cancelLark()).toBe(true);
    expect(hub.calls.length).toBe(callsBefore);
    expect(larkState().join?.recordingId).toBe("rec-cross-b");
    expect(larkState().join?.title).toBe("Owner B Tab Meeting");
    expect(localStorage.getItem("persona.meetings.lark_join")).toContain("rec-cross-b");

    // Duplicate storage event for the same already-observed token preserves Owner B's waiting join.
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "tok-cross-owner-b", storageArea: localStorage }));
    expect(larkState().join?.recordingId).toBe("rec-cross-b");
    expect(localStorage.getItem("persona.meetings.lark_join")).toContain("rec-cross-b");
  });

  it("preserves same-account cold reload and blocks cross-account or re-paired restore in fresh module realms", async () => {
    localStorage.clear();
    setToken("tok-cold-owner-a");
    storeKeptLarkJoin({
      request: { meeting_no: "123456789" },
      title: "Cold Reload Standup",
      recording_id: "rec-cold-a",
    });

    vi.resetModules();
    vi.doUnmock("../../../lib/api");
    const fetchMock = vi.fn(async (_input?: RequestInfo | URL) =>
      Response.json({ state: "waiting", recording_id: "rec-cold-a", message: "Still waiting" }),
    );
    vi.stubGlobal("fetch", fetchMock);
    try {
      // 1. Same-account fresh realm preserves waiting join on initial credentialOwner() publication and polls it.
      const mod1 = await import("./lark-join");
      const api1 = await import("../../../lib/api");
      expect(api1.credentialOwner()).toBe("credential-1");
      expect(mod1.larkState().join?.recordingId).toBe("rec-cold-a");
      await mod1.pollLark();
      expect(fetchMock).toHaveBeenCalledOnce();
      expect(String(fetchMock.mock.calls[0]?.[0])).toContain("/meetings/lark/join/rec-cold-a");

      // 2. Sign out and switch to Account B while module is unloaded: fresh realm rejects and purges Account A's record.
      fetchMock.mockClear();
      vi.resetModules();
      vi.doUnmock("../../../lib/api");
      const api2 = await import("../../../lib/api");
      api2.setToken("");
      api2.setPairedToken("tok-cold-owner-b");
      const mod2 = await import("./lark-join");
      expect(mod2.larkState().join).toBeNull();
      expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();
      await mod2.pollLark();
      expect(fetchMock).not.toHaveBeenCalled();

      // 3. Same-token re-pair while unloaded rotates credentialEpoch: fresh realm rejects and purges prior session's record.
      mod2.storeKeptLarkJoin({
        request: { meeting_no: "456789123" },
        title: "Prior Session Meeting",
        recording_id: "rec-cold-b",
      });
      expect(localStorage.getItem("persona.meetings.lark_join")).toContain("rec-cold-b");

      vi.resetModules();
      vi.doUnmock("../../../lib/api");
      const api3 = await import("../../../lib/api");
      api3.setPairedToken("tok-cold-owner-b");
      const mod3 = await import("./lark-join");
      expect(mod3.larkState().join).toBeNull();
      expect(localStorage.getItem("persona.meetings.lark_join")).toBeNull();
      await mod3.pollLark();
      expect(fetchMock).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  const makeUpcoming = (id: string, title: string, meetingNo = "123456789"): LarkUpcomingMeetings => ({
    calendar: "ready",
    events: [
      {
        event_id: id as never,
        title,
        start: at(-5),
        end: at(45),
        meeting_no: meetingNo,
        is_organizer: true,
        in_progress: false,
        private: false,
      },
    ],
  });

  const queueUpcoming = () => {
    const pending: Array<{ resolve: (v: unknown) => void; reject: (e: unknown) => void }> = [];
    hub.routes.set(
      "GET /meetings/lark/upcoming",
      () => new Promise((resolve, reject) => { pending.push({ resolve, reject }); }),
    );
    return pending;
  };

  it("reloads upcoming meetings when switching accounts during the initial in-flight load instead of staying stuck in loading", async () => {
    setToken("token-alpha");
    const pending = queueUpcoming();
    await open();

    expect(pending).toHaveLength(1);
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");

    // Switch to account beta while account alpha's initial upcoming read is still in flight.
    await act(async () => setToken("token-beta"));
    await flush();

    expect(pending).toHaveLength(2);
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");

    // Account alpha's stale response arrives late and must be ignored.
    await act(async () => pending[0].resolve(makeUpcoming("ev-alpha", "meeting-alpha", "111222333")));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");
    expect(host.textContent).not.toContain("meeting-alpha");

    // Account beta's response renders account beta's meetings.
    await act(async () => pending[1].resolve(makeUpcoming("ev-beta", "meeting-beta", "444555666")));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("ready");
    const rows = qa('[data-testid="lark-event"]');
    expect(rows).toHaveLength(1);
    expect(rows[0].textContent).toContain("meeting-beta");
    expect(host.textContent).not.toContain("meeting-alpha");
  });

  it("immediately clears loaded meetings and error state on account switch and reloads for the incoming account", async () => {
    setToken("token-alpha");
    const pending = queueUpcoming();
    await open();
    expect(pending).toHaveLength(1);

    await act(async () => pending[0].resolve(makeUpcoming("ev-alpha", "meeting-alpha", "111222333")));
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(1);
    expect(host.textContent).toContain("meeting-alpha");

    // Switch to account beta: old meetings must disappear immediately before account beta responds.
    await act(async () => setToken("token-beta"));
    await flush();
    expect(pending).toHaveLength(2);
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");
    expect(qa('[data-testid="lark-event"]')).toHaveLength(0);
    expect(host.textContent).not.toContain("meeting-alpha");

    await act(async () => pending[1].resolve(makeUpcoming("ev-beta", "meeting-beta", "444555666")));
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(1);
    expect(host.textContent).toContain("meeting-beta");

    // Account gamma fails to load; switching to account delta immediately clears the failed state.
    await act(async () => setToken("token-gamma"));
    await flush();
    expect(pending).toHaveLength(3);
    await act(async () => pending[2].reject(refusal(502, "lark_calendar_failed")));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("failed");
    expect(q('[data-testid="lark-calendar-retry"]')).not.toBeNull();

    await act(async () => setToken("token-delta"));
    await flush();
    expect(pending).toHaveLength(4);
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");
    expect(q('[data-testid="lark-calendar-retry"]')).toBeNull();

    await act(async () => pending[3].resolve(makeUpcoming("ev-delta", "meeting-delta", "777888999")));
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(1);
    expect(host.textContent).toContain("meeting-delta");
  });

  it("clears meetings, exits loading, and sends no unauthenticated requests on sign-out or temporary preview exit", async () => {
    setToken("token-alpha");
    const pending = queueUpcoming();
    await open();
    expect(pending).toHaveLength(1);

    await act(async () => pending[0].resolve(makeUpcoming("ev-alpha", "meeting-alpha", "111222333")));
    await flush();
    expect(host.textContent).toContain("meeting-alpha");

    const upcomingCalls = () => hub.calls.filter((c) => c.path === "/meetings/lark/upcoming").length;
    expect(upcomingCalls()).toBe(1);

    // Sign out: clears events, exits loading, and sends no request (even on visibilitychange).
    await act(async () => setToken(""));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("ready");
    expect(q('[data-testid="lark-calendar-empty"]')).not.toBeNull();
    expect(q('[data-testid="lark-calendar"] [role="status"]')).toBeNull();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(0);
    expect(host.textContent).not.toContain("meeting-alpha");
    expect(upcomingCalls()).toBe(1);

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
    await flush();
    expect(upcomingCalls()).toBe(1);

    // Sign back in during an in-flight load, then sign out before it settles.
    await act(async () => setToken("token-beta"));
    await flush();
    expect(upcomingCalls()).toBe(2);
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");

    await act(async () => setToken(""));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("ready");
    expect(q('[data-testid="lark-calendar-empty"]')).not.toBeNull();
    expect(upcomingCalls()).toBe(2);

    await act(async () => pending[1].resolve(makeUpcoming("ev-beta", "meeting-beta", "444555666")));
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(0);
    expect(host.textContent).not.toContain("meeting-beta");

    // Enter and exit a temporary read-only preview session.
    await act(async () => setTemporaryViewToken("jv_preview_space_a"));
    await flush();
    expect(upcomingCalls()).toBe(3);
    await act(async () => pending[2].resolve(makeUpcoming("ev-preview", "meeting-preview", "555666777")));
    await flush();
    expect(host.textContent).toContain("meeting-preview");

    await act(async () => clearTemporaryViewToken());
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("ready");
    expect(qa('[data-testid="lark-event"]')).toHaveLength(0);
    expect(host.textContent).not.toContain("meeting-preview");
    expect(upcomingCalls()).toBe(3);
  });

  it("fences rapid A -> B -> C account switches so late responses or errors from earlier accounts never overwrite C", async () => {
    setToken("token-alpha");
    const pending = queueUpcoming();
    await open();
    expect(pending).toHaveLength(1);

    await act(async () => setToken("token-beta"));
    await flush();
    expect(pending).toHaveLength(2);

    await act(async () => setToken("token-gamma"));
    await flush();
    expect(pending).toHaveLength(3);

    // Account gamma settles first and renders its meeting.
    await act(async () => pending[2].resolve(makeUpcoming("ev-gamma", "meeting-gamma", "333444555")));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("ready");
    expect(qa('[data-testid="lark-event"]')).toHaveLength(1);
    expect(host.textContent).toContain("meeting-gamma");

    // Stale responses and errors from alpha and beta settle afterwards and must not overwrite gamma.
    await act(async () => pending[1].resolve(makeUpcoming("ev-beta", "meeting-beta", "222333444")));
    await act(async () => pending[0].reject(refusal(502, "lark_calendar_failed")));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("ready");
    expect(qa('[data-testid="lark-event"]')).toHaveLength(1);
    expect(host.textContent).toContain("meeting-gamma");
    expect(host.textContent).not.toContain("meeting-beta");

    // Rapid switch again where earlier responses settle before the final account resolves.
    await act(async () => setToken("token-delta"));
    await flush();
    await act(async () => setToken("token-epsilon"));
    await flush();
    expect(pending).toHaveLength(5);

    await act(async () => pending[3].resolve(makeUpcoming("ev-delta", "meeting-delta", "666777888")));
    await flush();
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");
    expect(host.textContent).not.toContain("meeting-delta");

    await act(async () => pending[4].resolve(makeUpcoming("ev-epsilon", "meeting-epsilon", "888999000")));
    await flush();
    expect(qa('[data-testid="lark-event"]')).toHaveLength(1);
    expect(host.textContent).toContain("meeting-epsilon");
  });

  it("reloads on cross-tab storage switch and forced same-token re-pair and unsubscribes cleanly on unmount", async () => {
    setToken("token-alpha");
    const pending = queueUpcoming();
    await open();
    expect(pending).toHaveLength(1);

    await act(async () => pending[0].resolve(makeUpcoming("ev-alpha", "meeting-alpha", "111222333")));
    await flush();
    expect(host.textContent).toContain("meeting-alpha");

    // Cross-tab token change via storage event clears alpha and loads beta.
    await act(async () => {
      localStorage.setItem("persona.token", "token-beta");
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "token-beta", storageArea: localStorage }));
    });
    await flush();
    expect(pending).toHaveLength(2);
    expect(host.textContent).not.toContain("meeting-alpha");
    await act(async () => pending[1].resolve(makeUpcoming("ev-beta", "meeting-beta", "444555666")));
    await flush();
    expect(host.textContent).toContain("meeting-beta");

    // Forced same-token re-pair with blocked epoch storage still clears and reloads.
    const origSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === CREDENTIAL_EPOCH_KEY) throw new DOMException("blocked", "SecurityError");
      return origSetItem.call(this, k, v);
    });
    try {
      await act(async () => setPairedToken("token-beta"));
    } finally {
      setItemSpy.mockRestore();
    }
    await flush();
    expect(pending).toHaveLength(3);
    expect(q('[data-testid="lark-calendar"]')?.getAttribute("data-state")).toBe("loading");
    expect(host.textContent).not.toContain("meeting-beta");
    await act(async () => pending[2].resolve(makeUpcoming("ev-beta-next", "meeting-beta-repaired", "999888777")));
    await flush();
    expect(host.textContent).toContain("meeting-beta-repaired");

    // Unmount must unsubscribe storage and credential listeners without issuing further requests.
    const upcomingBeforeUnmount = hub.calls.filter((c) => c.path === "/meetings/lark/upcoming").length;
    const removeSpy = vi.spyOn(window, "removeEventListener");
    act(() => root.unmount());
    expect(removeSpy.mock.calls.some(([type]) => type === "storage")).toBe(true);
    removeSpy.mockRestore();

    await act(async () => {
      setToken("token-after-unmount");
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "token-after-unmount", storageArea: localStorage }));
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await flush();
    expect(hub.calls.filter((c) => c.path === "/meetings/lark/upcoming").length).toBe(upcomingBeforeUnmount);
  });

  it("clears manual calendar grant state and suppresses stale grant failure toasts across account switches", async () => {
    setToken("token-alpha");
    answer("GET /meetings/lark/upcoming", { calendar: "needs_grant", events: [] });
    const releaseGrantA = hold("POST /meetings/lark/calendar-grant");
    await open();
    expect(q('[data-testid="lark-grant-allow"]')).not.toBeNull();

    await click('[data-testid="lark-grant-allow"]');
    await act(async () => setToken("token-beta"));
    await flush();

    // Account beta can start its own calendar grant immediately while account alpha's grant is still in flight.
    const releaseGrantB = hold("POST /meetings/lark/calendar-grant");
    await click('[data-testid="lark-grant-allow"]');
    expect(hub.calls.filter((c) => c.method === "POST" && c.path === "/meetings/lark/calendar-grant")).toHaveLength(2);

    // Account alpha's late grant failure must not fire a toast under account beta.
    await releaseGrantA(new Error("alpha grant failed"));
    expect(toasts).toEqual([]);

    await releaseGrantB({ link: "https://accounts.example.com/authorize?code=BETA" });
    await flush();
    expect(q<HTMLAnchorElement>('a[data-testid="lark-grant-open"]')?.getAttribute("href")).toBe("https://accounts.example.com/authorize?code=BETA");
  });
});
