import { describe, expect, it } from "vitest";
import { handleDesktopCloseRequest, registerDesktopCloseHandler } from "./desktop-close";

describe("desktop-close", () => {
  it("returns false when no handler is registered", () => {
    expect(handleDesktopCloseRequest()).toBe(false);
  });

  it("runs handlers from highest priority first with LIFO tie-breaking and stops on first handled", () => {
    const order: string[] = [];
    const offLow = registerDesktopCloseHandler(() => {
      order.push("low");
      return true;
    }, 5);
    const offHigh1 = registerDesktopCloseHandler(() => {
      order.push("high1");
      return true;
    }, 20);
    const offHigh2 = registerDesktopCloseHandler(() => {
      order.push("high2");
      return false;
    }, 20);

    expect(handleDesktopCloseRequest()).toBe(true);
    expect(order).toEqual(["high2", "high1"]);

    offHigh1();
    offHigh2();
    order.length = 0;

    expect(handleDesktopCloseRequest()).toBe(true);
    expect(order).toEqual(["low"]);

    offLow();
    expect(handleDesktopCloseRequest()).toBe(false);
  });
});
