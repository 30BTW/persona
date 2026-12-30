// Apple G2 continuous-curvature SVG cutout and contour paths for the macOS 44 px control bay.
// Kept out of lib/mac-chrome.ts so non-macOS browsers do not download this SVG geometry on the first screen;
// only the already-lazy views/shell/overlays/MacChrome.tsx chunk imports it.

const BAY_ANCHOR_X = 224;
const BAY_CUTOUT_MAX = 222;
const BAY_RAIL_WIDTH = 56;
const BAY_RAIL_CUTOUT = BAY_ANCHOR_X - BAY_RAIL_WIDTH;
const BAY_RAMP_BX = 24;

const fmtCoord = (n: number): string => String(Math.round(n * 100) / 100);

/** Computes the Apple G2 continuous-curvature SVG cutout and contour paths at any bay depth `bx` (0 = rounded rect, 168 = rail, 222 = hidden). */
export function appleG2ContourAt(W: number, H: number, bx: number): { clip: string; stroke: string; rim: string } {
  const clipTail = `H ${W - 14} A 14,14 0 0 1 ${W},14 V ${H - 14} A 14,14 0 0 1 ${W - 14},${H} H 14 A 14,14 0 0 1 0,${H - 14}`;
  const strokeTail = `H ${W - 14} A 13.5,13.5 0 0 1 ${W - 0.5},14 V ${H - 14} A 13.5,13.5 0 0 1 ${W - 14},${H - 0.5} H 14 A 13.5,13.5 0 0 1 0.5,${H - 14}`;
  if (bx <= 0.5) {
    return {
      clip: `M 14,0 ${clipTail} V 14 A 14,14 0 0 1 14,0 Z`,
      stroke: `M 14,0.5 ${strokeTail} V 14 A 13.5,13.5 0 0 1 14,0.5 Z`,
      rim: `M 14,1.25 H ${W - 14}`,
    };
  }
  const t = Math.min(1, bx / BAY_RAMP_BX);
  const by = 44 * t;
  const sy = 0.5 + by;
  const x0 = bx < BAY_RAMP_BX ? 14 : bx - 10;
  const sx0 = bx < BAY_RAMP_BX ? 14 + 0.5 * t : bx - 9.5;
  const c = fmtCoord;
  return {
    clip: `M ${c(x0 + 32 * t)},0 ${clipTail} V ${c(by + 14)} C 0,${c(by + 5)} 5,${c(by)} 14,${c(by)} H ${c(x0)} C ${c(x0 + 11.5 * t)},${c(by)} ${c(x0 + 13.5 * t)},${c(by - 6 * t)} ${c(x0 + 16 * t)},${c(by / 2)} C ${c(x0 + 18.5 * t)},${c(6 * t)} ${c(x0 + 20.5 * t)},0 ${c(x0 + 32 * t)},0 Z`,
    stroke: `M ${c(sx0 + 32 * t)},0.5 ${strokeTail} V ${c(sy + 13.5)} C 0.5,${c(sy + 5)} 5,${c(sy)} 14,${c(sy)} H ${c(sx0)} C ${c(sx0 + 11.5 * t)},${c(sy)} ${c(sx0 + 13.5 * t)},${c(sy - 6 * t)} ${c(sx0 + 16 * t)},${c(0.5 + 21.75 * t)} C ${c(sx0 + 18.5 * t)},${c(0.5 + 5.75 * t)} ${c(sx0 + 20.5 * t)},0.5 ${c(sx0 + 32 * t)},0.5 Z`,
    rim: `M ${c(x0 + 32 * t)},1.25 H ${W - 14}`,
  };
}

/** Computes the 44 px co-linear Apple G2 continuous-curvature SVG cutout and contour paths for `<main>`. */
export function appleG2Contour(W: number, H: number, bay: "rail" | "hidden" | null): { clip: string; stroke: string; rim: string } {
  return appleG2ContourAt(W, H, bay === "rail" ? BAY_RAIL_CUTOUT : bay === "hidden" ? BAY_CUTOUT_MAX : 0);
}
