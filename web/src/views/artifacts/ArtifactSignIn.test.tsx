// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { ArtifactSignIn, clearArtifactSignInCache } from "./ArtifactSignIn";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

async function flush() {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

beforeEach(() => {
  clearArtifactSignInCache();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearArtifactSignInCache();
  vi.restoreAllMocks();
});

describe("ArtifactSignIn", () => {
  it("mints an owner session and redirects immediately without a click when already signed in", async () => {
    const mintOwnerSession = vi.fn().mockResolvedValue({
      public_url: "https://pages.example.com/s/tok_abc/",
      claim_url: "https://pages.example.com/s/tok_abc/__persona/claim?c=one_time_code",
      claim_expires_at: "2026-12-09T00:01:00Z",
    });
    const replaceLocation = vi.fn();

    act(() =>
      root.render(
        <ArtifactSignIn
          returnTo="/s/tok_abc/page?tab=1"
          deps={{ mintOwnerSession, replaceLocation, isTemporaryView: () => false }}
        />,
      ),
    );
    await flush();

    expect(mintOwnerSession).toHaveBeenCalledTimes(1);
    expect(mintOwnerSession).toHaveBeenCalledWith({ return_to: "/s/tok_abc/page?tab=1" });
    expect(replaceLocation).toHaveBeenCalledWith("https://pages.example.com/s/tok_abc/__persona/claim?c=one_time_code");
  });

  it("refuses missing or invalid return_to paths without calling the hub", async () => {
    const mintOwnerSession = vi.fn();
    const replaceLocation = vi.fn();

    for (const bad of [undefined, "", "https://evil.example.com/s/tok/", "//evil.example.com/s/tok/", "/p/preview/", "/s/tok/../other"]) {
      act(() =>
        root.render(
          <ArtifactSignIn
            returnTo={bad}
            deps={{ mintOwnerSession, replaceLocation, isTemporaryView: () => false }}
          />,
        ),
      );
      await flush();
      expect(host.querySelector('[data-sign-in-state="invalid"]')).not.toBeNull();
    }

    expect(mintOwnerSession).not.toHaveBeenCalled();
    expect(replaceLocation).not.toHaveBeenCalled();
  });

  it("refuses an unsafe same-origin or malformed claim_url", async () => {
    const mintOwnerSession = vi.fn().mockResolvedValue({
      public_url: "https://pages.example.com/s/tok_abc/",
      claim_url: `${window.location.origin}/s/tok_abc/__persona/claim?c=bad`,
      claim_expires_at: "2026-12-09T00:01:00Z",
    });
    const replaceLocation = vi.fn();

    act(() =>
      root.render(
        <ArtifactSignIn
          returnTo="/s/tok_abc/"
          deps={{ mintOwnerSession, replaceLocation, isTemporaryView: () => false }}
        />,
      ),
    );
    await flush();

    expect(replaceLocation).not.toHaveBeenCalled();
    expect(host.querySelector('[data-sign-in-state="failed"]')).not.toBeNull();
    expect(host.textContent).toContain(t("artifacts.sign_in_unsafe_url"));
  });

  it("prompts to sign in as owner when in a temporary read-only session", async () => {
    const mintOwnerSession = vi.fn();
    const onSignIn = vi.fn();

    act(() =>
      root.render(
        <ArtifactSignIn
          returnTo="/s/tok_abc/"
          onSignIn={onSignIn}
          deps={{ mintOwnerSession, isTemporaryView: () => true }}
        />,
      ),
    );
    await flush();

    expect(mintOwnerSession).not.toHaveBeenCalled();
    expect(host.querySelector('[data-sign-in-state="owner_required"]')).not.toBeNull();

    const btn = host.querySelector<HTMLButtonElement>('[data-action="sign-in-as-owner"]')!;
    act(() => btn.click());
    expect(onSignIn).toHaveBeenCalledTimes(1);
  });

  it("shows not-found state on 404 and allows retrying transient failures", async () => {
    const mint404 = vi.fn().mockRejectedValue(new ApiError(404, "Not found", { code: "not_found" }));
    act(() =>
      root.render(
        <ArtifactSignIn
          returnTo="/s/tok_gone/"
          deps={{ mintOwnerSession: mint404, isTemporaryView: () => false }}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-sign-in-state="not_found"]')).not.toBeNull();

    clearArtifactSignInCache();
    let calls = 0;
    const mintFlaky = vi.fn().mockImplementation(async () => {
      calls++;
      if (calls === 1) throw new ApiError(503, "Temporarily unavailable", { code: "unavailable" });
      return {
        public_url: "https://pages.example.com/s/tok_ok/",
        claim_url: "https://pages.example.com/s/tok_ok/__persona/claim?c=retry_ok",
        claim_expires_at: "2026-12-09T00:01:00Z",
      };
    });
    const replaceLocation = vi.fn();

    act(() =>
      root.render(
        <ArtifactSignIn
          returnTo="/s/tok_ok/"
          deps={{ mintOwnerSession: mintFlaky, replaceLocation, isTemporaryView: () => false }}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-sign-in-state="failed"]')).not.toBeNull();

    const retryBtn = host.querySelector<HTMLButtonElement>('[data-action="retry-sign-in"]')!;
    act(() => retryBtn.click());
    await flush();

    expect(mintFlaky).toHaveBeenCalledTimes(2);
    expect(replaceLocation).toHaveBeenCalledWith("https://pages.example.com/s/tok_ok/__persona/claim?c=retry_ok");
  });

  it("explains that a device still needing an owner's approval must be allowed in Hub Admin, then retries (#27892)", async () => {
    let approved = false;
    const mintOwnerSession = vi.fn().mockImplementation(async () => {
      if (!approved) {
        throw new ApiError(403, "This device isn't approved to manage published pages yet.", { code: "owner_enrollment_required" });
      }
      return {
        public_url: "https://pages.example.com/s/tok_ok/",
        claim_url: "https://pages.example.com/s/tok_ok/__persona/claim?c=approved",
        claim_expires_at: "2026-12-09T00:01:00Z",
      };
    });
    const replaceLocation = vi.fn();

    act(() =>
      root.render(
        <ArtifactSignIn
          returnTo="/s/tok_ok/"
          deps={{ mintOwnerSession, replaceLocation, isTemporaryView: () => false }}
        />,
      ),
    );
    await flush();

    expect(host.querySelector('[data-sign-in-state="needs_approval"]')).not.toBeNull();
    expect(host.textContent).toContain(t("artifacts.owner_enrollment_title"));
    expect(host.textContent).toContain(t("artifacts.owner_enrollment_detail"));
    expect(host.textContent).not.toContain("owner_enrollment_required");
    expect(host.querySelector('[data-action="sign-in-as-owner"]')).toBeNull();

    approved = true;
    act(() => host.querySelector<HTMLButtonElement>('[data-action="retry-sign-in"]')!.click());
    await flush();
    expect(mintOwnerSession).toHaveBeenCalledTimes(2);
    expect(replaceLocation).toHaveBeenCalledWith("https://pages.example.com/s/tok_ok/__persona/claim?c=approved");
  });
});
