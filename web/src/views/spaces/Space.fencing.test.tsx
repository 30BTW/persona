// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "../../lib/api";
import { openFirstScreenGateForRoute } from "../../lib/first-screen-gate";
import { reset as resetStore } from "../../lib/store";
import type { SpaceMd, Track } from "../../lib/tracks";
import { createPrng } from "../../test/mbt-engine";

interface PendingMdReq {
  id: number;
  slug: string;
  owner: string;
  settled: boolean;
  resolve: (md: SpaceMd) => void;
  reject: (err: Error) => void;
}

interface PendingStartReq {
  id: number;
  slug: string;
  owner: string;
  settled: boolean;
  resolve: (r: { session: { machine_id: string; session_id: string } }) => void;
  reject: (err: Error) => void;
}

interface PendingArchiveReq {
  id: number;
  slug: string;
  owner: string;
  settled: boolean;
  resolve: (t: Track) => void;
  reject: (err: Error) => void;
}

const mocks = vi.hoisted(() => ({
  tracks: [] as Track[],
  mdReqs: [] as PendingMdReq[],
  startReqs: [] as PendingStartReq[],
  archiveReqs: [] as PendingArchiveReq[],
  navigated: [] as unknown[],
  notedTracks: [] as Track[],
  onSend: null as null | ((out: { text: string; images: unknown[] }) => Promise<boolean>),
  onSavedMd: null as null | ((md: SpaceMd) => void),
}));

vi.mock("../../lib/router", async (orig) => {
  const actual = await orig<typeof import("../../lib/router")>();
  return {
    ...actual,
    navigate: vi.fn((route: unknown) => {
      mocks.navigated.push(route);
    }),
  };
});

vi.mock("../../lib/tracks", async (orig) => {
  const actual = await orig<typeof import("../../lib/tracks")>();
  return {
    ...actual,
    useTracks: () => ({ tracks: mocks.tracks, supported: true }),
    readSpaceMd: vi.fn((slug: string) =>
      new Promise<SpaceMd>((resolve, reject) => {
        const req: PendingMdReq = {
          id: mocks.mdReqs.length + 1,
          slug,
          owner: credentialOwner(),
          settled: false,
          resolve: (md) => {
            req.settled = true;
            resolve(md);
          },
          reject: (e) => {
            req.settled = true;
            reject(e);
          },
        };
        mocks.mdReqs.push(req);
      }),
    ),
    startSpaceConversation: vi.fn((slug: string) =>
      new Promise<{ session: { machine_id: string; session_id: string } }>((resolve, reject) => {
        const req: PendingStartReq = {
          id: mocks.startReqs.length + 1,
          slug,
          owner: credentialOwner(),
          settled: false,
          resolve: (r) => {
            req.settled = true;
            resolve(r);
          },
          reject: (e) => {
            req.settled = true;
            reject(e);
          },
        };
        mocks.startReqs.push(req);
      }),
    ),
    changeTrack: vi.fn((slug: string) =>
      new Promise<Track>((resolve, reject) => {
        const req: PendingArchiveReq = {
          id: mocks.archiveReqs.length + 1,
          slug,
          owner: credentialOwner(),
          settled: false,
          resolve: (t) => {
            req.settled = true;
            resolve(t);
          },
          reject: (e) => {
            req.settled = true;
            reject(e);
          },
        };
        mocks.archiveReqs.push(req);
      }),
    ),
    noteTrack: vi.fn((track: Track) => {
      mocks.notedTracks.push(track);
    }),
  };
});

vi.mock("./conversations", () => ({
  useSpaceConversations: () => ({ list: [], mid: "mac-1", error: "", reload: vi.fn(async () => {}) }),
}));
vi.mock("./SpaceSupervisor", () => ({ SpaceSupervisor: () => null }));
vi.mock("./entries/SpaceEntriesSection", () => ({ SpaceEntriesSection: () => null }));
vi.mock("./SpaceMdEditor", () => ({
  SpaceMdEditor: ({ open, onSaved }: { open: boolean; onSaved?: (md: SpaceMd) => void }) => {
    mocks.onSavedMd = onSaved ?? null;
    return open ? <div data-testid="mock-md-editor" /> : null;
  },
}));
vi.mock("../shell/chat/ChatView", () => ({ ChatView: () => <div data-testid="mock-chat-view" /> }));
vi.mock("../shell/chat/Composer", () => ({
  Composer: ({ onSend }: { onSend: (out: { text: string; images: unknown[] }) => Promise<boolean> }) => {
    mocks.onSend = onSend;
    return <div data-testid="mock-composer" />;
  },
}));
vi.mock("../chat/ModelPill", () => ({ AssistantModelPill: () => null }));

import { Space } from "./Space";
import { t } from "../../i18n";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeTrack(slug: string, title: string): Track {
  return {
    slug,
    kind: "space",
    title,
    icon: "wallet",
    description: `${title} description`,
    default_categories: [],
    template: "space",
    builtin: false,
    archived: false,
    revision: 1,
    config: {
      schema: 1,
      template: "space",
      context: "track",
      default_categories: [],
      tag_focus: [],
      rhythms: [],
      attention: { push_cap: "P0", deep_default: "quick", enter_mode: "none" },
      supervision: "none",
      usage: [],
      assembly: "track",
      capture_target: true,
      channels: [],
      sidebar: { group: "spaces" },
    },
  };
}

describe("Space fencing across space switches, credential switches, and duplicate mutations", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 8; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    mocks.tracks = [makeTrack("alpha", "Alpha"), makeTrack("beta", "Beta"), makeTrack("gamma", "Gamma")];
    mocks.mdReqs.length = 0;
    mocks.startReqs.length = 0;
    mocks.archiveReqs.length = 0;
    mocks.navigated.length = 0;
    mocks.notedTracks.length = 0;
    mocks.onSend = null;
    mocks.onSavedMd = null;
    resetStore();
    openFirstScreenGateForRoute({ name: "track", slug: "alpha", fresh: true });
    await act(async () => setToken("space-init"));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    resetStore();
  });

  it("isolates saved and read SPACE.md across space and credential switches", async () => {
    await act(async () => setToken("space-owner-a"));
    const ownerA = credentialOwner();
    await act(async () => root.render(<Space slug="alpha" fresh onToggleSidebar={() => {}} />));
    await flush();

    // Save SPACE.md on alpha.
    expect(mocks.onSavedMd).not.toBeNull();
    await act(async () => {
      mocks.onSavedMd!({
        content: `# Alpha\n\nSaved secret note for ${ownerA}/alpha`,
        digest: "d-alpha",
        state: "",
      });
    });
    await flush();
    expect(host.textContent).toContain(`Saved secret note for ${ownerA}/alpha`);

    // Navigate to beta: alpha's saved SPACE.md MUST NOT leak onto beta!
    await act(async () => root.render(<Space slug="beta" fresh onToggleSidebar={() => {}} />));
    await flush();
    expect(host.textContent).not.toContain(`Saved secret note for ${ownerA}/alpha`);

    // Resolve beta's SPACE.md, then switch credential owner: beta under owner A must not stay visible under owner B.
    const betaReq = mocks.mdReqs.find((r) => r.slug === "beta" && r.owner === ownerA)!;
    expect(betaReq).toBeDefined();
    await act(async () =>
      betaReq.resolve({
        content: `# Beta\n\nLoaded note for ${ownerA}/beta`,
        digest: "d-beta",
        state: "",
      }),
    );
    await flush();
    expect(host.textContent).toContain(`Loaded note for ${ownerA}/beta`);

    await act(async () => setToken("space-owner-b"));
    const ownerB = credentialOwner();
    await flush();
    expect(host.textContent).not.toContain(`Loaded note for ${ownerA}/beta`);
    const betaOwnerBReq = mocks.mdReqs.find((r) => r.slug === "beta" && r.owner === ownerB);
    expect(betaOwnerBReq).toBeDefined();
  });

  it("blocks same-tick double startSpaceConversation and fences stale start navigation across space/owner switches", async () => {
    await act(async () => setToken("space-start-a"));
    await act(async () => root.render(<Space slug="alpha" fresh onToggleSidebar={() => {}} />));
    await flush();
    expect(mocks.onSend).not.toBeNull();

    // Same-tick double send must dispatch only ONE startSpaceConversation.
    let p1!: Promise<boolean>;
    let p2!: Promise<boolean>;
    await act(async () => {
      p1 = mocks.onSend!({ text: "hello", images: [] });
      p2 = mocks.onSend!({ text: "hello", images: [] });
    });
    expect(mocks.startReqs).toHaveLength(1);
    expect(await p2).toBe(false);

    // Switch to beta before alpha's start finishes -> alpha's late resolution must NOT navigate back to alpha!
    await act(async () => root.render(<Space slug="beta" fresh onToggleSidebar={() => {}} />));
    await flush();
    await act(async () =>
      mocks.startReqs[0]!.resolve({ session: { machine_id: "mac-1", session_id: "sid-stale-alpha" } }),
    );
    await flush();
    expect(await p1).toBe(false);
    expect(mocks.navigated).toHaveLength(0);
  });

  it("blocks same-tick double archive and fences stale archive completion across unmount/switch", async () => {
    await act(async () => setToken("space-arch-a"));
    await act(async () => root.render(<Space slug="alpha" fresh onToggleSidebar={() => {}} />));
    await flush();

    // Open archive dialog via overflow menu or inline archive button.
    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("spaces.actions")}"]`);
    if (moreBtn) {
      await act(async () => moreBtn.click());
      await flush();
      const archiveItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) =>
        el.textContent?.includes(t("spaces.archive")),
      );
      expect(archiveItem).toBeDefined();
      await act(async () => archiveItem!.click());
    } else {
      const inlineArchive = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("spaces.archive")}"]`);
      expect(inlineArchive).not.toBeNull();
      await act(async () => inlineArchive!.click());
    }
    await flush();

    const confirmBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("spaces.archive") && b.closest('[role="dialog"]'),
    );
    expect(confirmBtn).toBeDefined();

    // Same-tick double-click on confirm must fire only ONE changeTrack call.
    await act(async () => {
      confirmBtn!.click();
      confirmBtn!.click();
    });
    expect(mocks.archiveReqs).toHaveLength(1);

    // Switch to beta before archive settles -> stale completion must not noteTrack or navigate!
    await act(async () => root.render(<Space slug="beta" fresh onToggleSidebar={() => {}} />));
    await flush();
    await act(async () => mocks.archiveReqs[0]!.resolve({ ...mocks.tracks[0]!, archived: true }));
    await flush();
    expect(mocks.notedTracks).toHaveLength(0);
    expect(mocks.navigated).toHaveLength(0);
  });

  it("preserves (owner, slug) SPACE.md and start fencing under bounded seeded MBT interleavings", async () => {
    const slugs = ["alpha", "beta", "gamma"] as const;
    const tokens = ["mbt-sp-1", "mbt-sp-2"] as const;
    const seeds = [19, 41, 101, 251];
    let slugSwitches = 0;
    let ownerSwitches = 0;
    let staleMdSettled = 0;
    let freshMdRendered = 0;
    let staleStarts = 0;

    for (const seed of seeds) {
      const rng = createPrng(seed);
      mocks.mdReqs.length = 0;
      mocks.startReqs.length = 0;
      mocks.navigated.length = 0;

      let activeSlug: string = slugs[0];
      let activeToken: string = tokens[0];
      await act(async () => setToken(activeToken));
      await act(async () => root.render(<Space slug={activeSlug} fresh onToggleSidebar={() => {}} />));
      await flush();

      for (let step = 0; step < 50; step++) {
        const openMds = mocks.mdReqs.filter((r) => !r.settled);
        const openStarts = mocks.startReqs.filter((r) => !r.settled);
        const choice = rng.int(6);
        if (choice === 0) {
          const next = rng.pick(slugs);
          if (next !== activeSlug) slugSwitches++;
          activeSlug = next;
          await act(async () => root.render(<Space slug={activeSlug} fresh onToggleSidebar={() => {}} />));
        } else if (choice === 1) {
          const next = rng.pick(tokens);
          if (next !== activeToken) ownerSwitches++;
          activeToken = next;
          await act(async () => setToken(activeToken));
        } else if (choice === 2 && mocks.onSend) {
          await act(async () => {
            void mocks.onSend!({ text: `msg-${step}`, images: [] });
          });
        } else if (choice === 3 && openStarts.length > 0) {
          const req = rng.pick(openStarts);
          const curOwner = credentialOwner();
          const isStale = req.slug !== activeSlug || req.owner !== curOwner;
          const navBefore = mocks.navigated.length;
          await act(async () => req.resolve({ session: { machine_id: "mac-1", session_id: `sid-${req.id}` } }));
          await flush();
          if (isStale) {
            staleStarts++;
            expect(mocks.navigated.length).toBe(navBefore);
          }
        } else if (openMds.length > 0) {
          const req = rng.bool(0.4) ? openMds[openMds.length - 1]! : rng.pick(openMds);
          const curOwner = credentialOwner();
          const isStale = req.slug !== activeSlug || req.owner !== curOwner;
          if (rng.bool(0.8)) {
            await act(async () =>
              req.resolve({
                content: `# ${req.slug}\n\nMARKER:${req.owner}:${req.slug}:${req.id}`,
                digest: `d-${req.id}`,
                state: "",
              }),
            );
          } else {
            await act(async () => req.reject(new Error(`md-err-${req.id}`)));
          }
          await flush();
          if (isStale) staleMdSettled++;
          else if (host.textContent?.includes(`MARKER:${curOwner}:${activeSlug}:${req.id}`)) freshMdRendered++;
        }

        // Invariant: any rendered MARKER in SPACE.md must belong to the active (owner, slug).
        const curOwner = credentialOwner();
        const match = host.textContent?.match(/MARKER:([^:\s]+):([^:\s]+):(\d+)/);
        if (match) {
          expect(match[1]).toBe(curOwner);
          expect(match[2]).toBe(activeSlug);
        }
      }
    }

    expect(slugSwitches).toBeGreaterThan(10);
    expect(ownerSwitches).toBeGreaterThan(10);
    expect(staleMdSettled).toBeGreaterThan(10);
    expect(freshMdRendered).toBeGreaterThan(5);
    expect(staleStarts).toBeGreaterThan(0);
  });
});
