import { beforeEach, describe, expect, it, vi } from "vitest";

const { apiMock, helloListeners, credListeners, MockApiError } = vi.hoisted(() => {
  class HoistedApiError extends Error {
    status: number;
    body: Record<string, unknown>;
    constructor(status: number, message: string, body: Record<string, unknown> = {}) {
      super(message);
      this.status = status;
      this.body = body;
    }
    get code(): string | undefined {
      return typeof this.body.code === "string" ? this.body.code : undefined;
    }
  }

  return {
    apiMock: vi.fn(),
    MockApiError: HoistedApiError,
    helloListeners: new Set<() => void>(),
    credListeners: new Set<() => void>(),
  };
});

vi.mock("./api", () => ({
  api: apiMock,
  ApiError: MockApiError,
  onCredentialChange: (fn: () => void) => {
    credListeners.add(fn);
    return () => { credListeners.delete(fn); };
  },
}));

vi.mock("./first-screen-gate", () => ({
  whenFirstMessages: (fn: () => void) => fn(),
}));

vi.mock("./store", () => ({
  onHubEvent: (type: string, fn: () => void) => {
    if (type === "hello") helloListeners.add(fn);
    return () => { helloListeners.delete(fn); };
  },
}));

import { getArtifactsEnabled, refreshArtifactsAvailability } from "./artifacts-availability";

function fireHello() {
  helloListeners.forEach((fn) => fn());
}

function fireCredentialChange() {
  credListeners.forEach((fn) => fn());
}

describe("artifacts-availability", () => {
  beforeEach(() => {
    apiMock.mockReset();
    fireCredentialChange();
  });

  it.each([
    "human_owner_required",
    "master_token_local_only",
    "forbidden",
    "permission_denied",
    "readonly_sessions_disabled",
  ])("latches 403 %s for the current credential and skips hello reconnect probes until credential change", async (code) => {
    apiMock.mockRejectedValueOnce(new MockApiError(403, "refused", { code }));

    await refreshArtifactsAvailability();
    expect(getArtifactsEnabled()).toBe(false);
    expect(apiMock).toHaveBeenCalledTimes(1);

    // Subsequent hello reconnects and refreshes must not hammer /artifacts/config.
    fireHello();
    fireHello();
    await refreshArtifactsAvailability();
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(getArtifactsEnabled()).toBe(false);

    // Replacing the credential clears the refusal and allows probing again.
    fireCredentialChange();
    expect(getArtifactsEnabled()).toBeNull();

    apiMock.mockResolvedValueOnce({ enabled: true });
    fireHello();
    await vi.waitFor(() => {
      expect(getArtifactsEnabled()).toBe(true);
    });
    expect(apiMock).toHaveBeenCalledTimes(2);
  });

  it("retries owner_enrollment_required on hello reconnect because an admin may approve the same device", async () => {
    apiMock.mockRejectedValueOnce(
      new MockApiError(403, "needs approval", { code: "owner_enrollment_required" }),
    );

    await refreshArtifactsAvailability();
    expect(getArtifactsEnabled()).toBe(false);
    expect(apiMock).toHaveBeenCalledTimes(1);

    apiMock.mockResolvedValueOnce({ enabled: true });
    fireHello();
    await vi.waitFor(() => {
      expect(getArtifactsEnabled()).toBe(true);
    });
    expect(apiMock).toHaveBeenCalledTimes(2);
  });

  it("retries proxy/edge 403 responses (edge_auth or codeless) on hello reconnect", async () => {
    apiMock.mockRejectedValueOnce(new MockApiError(403, "sign in", { code: "edge_auth" }));
    await refreshArtifactsAvailability();
    expect(getArtifactsEnabled()).toBe(false);

    apiMock.mockRejectedValueOnce(new MockApiError(403, "proxy forbidden", {}));
    fireHello();
    await vi.waitFor(() => {
      expect(apiMock).toHaveBeenCalledTimes(2);
    });

    apiMock.mockResolvedValueOnce({ enabled: true });
    fireHello();
    await vi.waitFor(() => {
      expect(getArtifactsEnabled()).toBe(true);
    });
    expect(apiMock).toHaveBeenCalledTimes(3);
  });

  it("retries transient non-403 failures on hello reconnect", async () => {
    apiMock.mockRejectedValueOnce(new MockApiError(503, "unavailable", { code: "unavailable" }));

    await refreshArtifactsAvailability();
    expect(getArtifactsEnabled()).toBe(false);
    expect(apiMock).toHaveBeenCalledTimes(1);

    apiMock.mockResolvedValueOnce({ enabled: true });
    fireHello();
    await vi.waitFor(() => {
      expect(getArtifactsEnabled()).toBe(true);
    });
    expect(apiMock).toHaveBeenCalledTimes(2);
  });

  it("does not latch a stale 403 refusal that resolves after a credential change", async () => {
    let rejectFirst!: (err: unknown) => void;
    apiMock.mockImplementationOnce(
      () => new Promise((_, reject) => {
        rejectFirst = reject;
      }),
    );

    const first = refreshArtifactsAvailability();
    fireCredentialChange();
    rejectFirst(new MockApiError(403, "refused", { code: "human_owner_required" }));
    await first;

    apiMock.mockResolvedValueOnce({ enabled: true });
    fireHello();
    await vi.waitFor(() => {
      expect(getArtifactsEnabled()).toBe(true);
    });
    expect(apiMock).toHaveBeenCalledTimes(2);
  });
});
