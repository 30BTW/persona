// @vitest-environment jsdom
import { setImmediate } from "node:timers/promises";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { currentLanguage } from "../i18n";
import { api, credentialOwner, getToken, handleUnauthorized, setToken } from "./api";
import { startEarlyReads, takeEarlyAssistant } from "./early-reads";
import { reloadForSignIn } from "./edge-auth";
import { chooseManager, chosenManager, MANAGER_HEADER, managerHeaderFor, resetManagerChoice } from "./manager-choice";

vi.mock("./edge-auth", async (load) => ({
  ...await load<typeof import("./edge-auth")>(),
  reloadForSignIn: vi.fn(),
}));

const body = { main: "main", conversations: [] };
const etag = 'W/"early"';
const fetcher = vi.fn<typeof fetch>();
const context = () => ({
  owner: credentialOwner(),
  token: getToken(),
  page: chosenManager() ?? "",
  route: managerHeaderFor("/assistant") ?? "",
});

beforeEach(() => {
  history.replaceState(null, "", "/");
  localStorage.setItem("persona.language", currentLanguage());
  setToken("saved-token");
  fetcher.mockReset().mockImplementation(async () => Response.json(body, { headers: { ETag: etag } }));
  vi.stubGlobal("fetch", fetcher);
  vi.mocked(reloadForSignIn).mockClear();
});

afterEach(() => {
  takeEarlyAssistant(context());
  setToken("");
  resetManagerChoice();
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it.each(["/settings", "/persona/chat-id", "/#authorize-browser?code=example", "/?token=new", "/#token=new", "/?token="])(
  "skips the early request at %s", (address) => {
    history.replaceState(null, "", address);
    startEarlyReads();
    expect(fetcher).not.toHaveBeenCalled();
    expect(takeEarlyAssistant(context())).toBeUndefined();
  },
);

it("skips the early request without a token", () => {
  setToken("");
  startEarlyReads();
  expect(fetcher).not.toHaveBeenCalled();
});

it("skips the early request when Developing Persona is enabled", () => {
  localStorage.setItem("persona.devMode", "2026-12-05T00:00:00.000Z");
  startEarlyReads();
  expect(fetcher).not.toHaveBeenCalled();
});

it("sends the saved token, preferred language and picked manager before the catalog changes", () => {
  history.replaceState(null, "", "/persona/");
  chooseManager("other-manager");
  localStorage.setItem("persona.language", "ja");
  expect(currentLanguage()).not.toBe("ja");
  startEarlyReads();

  expect(fetcher).toHaveBeenCalledExactlyOnceWith("/api/v1/assistant", expect.objectContaining({ cache: "no-store" }));
  const headers = new Headers(fetcher.mock.calls[0][1]?.headers);
  expect(headers.get("Authorization")).toBe("Bearer saved-token");
  expect(headers.get("Accept-Language")).toBe("ja");
  expect(headers.get(MANAGER_HEADER)).toBe("other-manager");
  expect(headers.get("If-None-Match")).toBeNull();
});

it("sends the temporary view token from session storage and omits the default manager header", async () => {
  setToken("");
  sessionStorage.setItem("persona.viewToken", "jv_view");
  startEarlyReads();

  expect(fetcher).toHaveBeenCalledOnce();
  const headers = new Headers(fetcher.mock.calls[0][1]?.headers);
  expect(headers.get("Authorization")).toBe("Bearer jv_view");
  expect(headers.get(MANAGER_HEADER)).toBeNull();
  await expect(takeEarlyAssistant(context())).resolves.toEqual({ body, etag });
});

it("hands out the answer only once, even while the request is in flight", async () => {
  startEarlyReads();
  const answer = takeEarlyAssistant(context());
  expect(takeEarlyAssistant(context())).toBeUndefined();
  await expect(answer).resolves.toEqual({ body, etag });
});

it.each(["owner", "token", "page", "route"] as const)("discards the answer when its %s differs", (field) => {
  startEarlyReads();
  expect(takeEarlyAssistant({ ...context(), [field]: "different" })).toBeUndefined();
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it("discards the answer when its language differs from the loaded catalog", () => {
  localStorage.setItem("persona.language", "ja");
  startEarlyReads();
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it("discards an answer older than 15 seconds", () => {
  const clock = vi.spyOn(Date, "now").mockReturnValue(1_000);
  startEarlyReads();
  clock.mockReturnValue(16_001);
  expect(takeEarlyAssistant(context())).toBeUndefined();
});

it("does not call the unauthorized handler on a JSON 401", async () => {
  const unauthorized = vi.fn();
  const restore = handleUnauthorized(unauthorized);
  try {
    fetcher.mockResolvedValueOnce(Response.json({}, { status: 401 }));
    startEarlyReads();
    await expect(takeEarlyAssistant(context())).rejects.toMatchObject({ status: 401 });
    expect(unauthorized).not.toHaveBeenCalled();
    expect(reloadForSignIn).not.toHaveBeenCalled();
  } finally {
    restore();
  }
});

it("does not reload when the front sign-in layer intercepts the request", async () => {
  fetcher.mockResolvedValueOnce(new Response(null, { status: 302 }));
  startEarlyReads();
  await expect(takeEarlyAssistant(context())).rejects.toMatchObject({ status: 302 });
  expect(reloadForSignIn).not.toHaveBeenCalled();
});

it("does not emit an unhandled rejection when an unclaimed early request returns 503", async () => {
  const unhandled = vi.fn();
  process.on("unhandledRejection", unhandled);
  try {
    fetcher.mockResolvedValueOnce(Response.json({}, { status: 503 }));
    startEarlyReads();

    // Let Node report any unhandled rejection from the request's promise chain.
    await setImmediate();
    expect(fetcher).toHaveBeenCalledOnce();
    expect(unhandled).not.toHaveBeenCalled();
  } finally {
    process.off("unhandledRejection", unhandled);
  }
});

it("keeps the early request out of the GET deduplication table", async () => {
  startEarlyReads();
  const { owner, token } = context();
  await api("/assistant", {
    token, tokenOwner: owner, cache: "no-store", skipManagerSelection: true,
  });
  await takeEarlyAssistant(context());
  expect(fetcher).toHaveBeenCalledTimes(2);
});
