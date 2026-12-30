// @vitest-environment jsdom
import { act, lazy, Suspense, useEffect, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PerAssistant } from "./PerAssistant";
import type { Route } from "../lib/router";

vi.mock("../lib/manager-choice", () => ({ useChosenManager: () => undefined }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const route = { name: "home" } as Route;
let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PerAssistant route commit probe", () => {
  it("does not remount children when only the route identity changes", () => {
    let mounts = 0;
    const onCommit = vi.fn();
    function Page() {
      useEffect(() => { mounts += 1; }, []);
      return <div>page</div>;
    }
    const render = (routeKey: string) => (
      <Suspense fallback={<div>loading</div>}>
        <PerAssistant route={route} commitRouteKey={routeKey} onRouteCommit={onCommit}>
          <Page />
        </PerAssistant>
      </Suspense>
    );

    act(() => root.render(render("/persona")));
    act(() => root.render(render("/inbox/one?focus=two")));

    expect(mounts).toBe(1);
    expect(onCommit).toHaveBeenLastCalledWith("/inbox/one?focus=two");
  });

  it("reports a suspended route only after its content commits", async () => {
    const onCommit = vi.fn();
    let resolvePage!: (value: { default: () => ReactElement }) => void;
    const LazyPage = lazy(() => new Promise<{ default: () => ReactElement }>((resolve) => {
      resolvePage = resolve;
    }));
    const render = (routeKey: string, suspended: boolean) => (
      <Suspense fallback={<div>loading</div>}>
        <PerAssistant route={route} commitRouteKey={routeKey} onRouteCommit={onCommit}>
          {suspended ? <LazyPage /> : <div>ready</div>}
        </PerAssistant>
      </Suspense>
    );

    act(() => root.render(render("/persona", false)));
    expect(onCommit).toHaveBeenLastCalledWith("/persona");

    act(() => root.render(render("/inbox/one", true)));
    expect(onCommit).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolvePage({ default: () => <div>loaded inbox</div> });
      await Promise.resolve();
    });
    expect(onCommit).toHaveBeenLastCalledWith("/inbox/one");
  });
});
