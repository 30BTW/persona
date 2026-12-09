// An extension chart's line shape and its hover read-out's order and place (views/extensions/ExtensionChart.tsx, #27942).
// Only the chart engine imports this, so it travels in the engine's own lazy chunk.
import { labelWidth } from "./extension-ui-presentation";

/**
 * Each point's slope for a monotone cubic (Fritsch–Carlson, as d3's curveMonotoneX and the Swift Charts `.monotone`
 * iOS draws): flat where the points on either side are both higher or both lower, else the mean of its two secants
 * held to twice the smaller one; the ends one-sided. Those limits keep each piece between its two points.
 */
function slopes(xs: readonly number[], ys: readonly number[]): number[] {
  const n = xs.length;
  const secant = (i: number) => (ys[i + 1] - ys[i]) / (xs[i + 1] - xs[i] || 1);
  const m: number[] = [];
  for (let i = 1; i < n - 1; i++) {
    const h0 = xs[i] - xs[i - 1];
    const h1 = xs[i + 1] - xs[i];
    const s0 = secant(i - 1);
    const s1 = secant(i);
    m[i] = s0 * s1 <= 0 ? 0 : Math.sign(s0) * Math.min(2 * Math.abs(s0), 2 * Math.abs(s1), Math.abs((s0 * h1 + s1 * h0) / (h0 + h1)));
  }
  m[0] = n > 2 ? (3 * secant(0) - m[1]) / 2 : secant(0);
  m[n - 1] = n > 2 ? (3 * secant(n - 2) - m[n - 2]) / 2 : secant(n - 2);
  return m;
}

const num = (v: number) => +v.toFixed(1);

/**
 * SVG path data for a smooth curve through the points: it passes through every one and, between two neighbours, only
 * goes from one to the other, so it never overshoots them (a percent stays within 0–100) and draws no peak or dip the
 * data does not have. The x values run one way, either way: the bottom edge of an area traced backwards follows the
 * same curve. `start` "L" continues a path instead of starting one.
 */
export function curvePath(xs: readonly number[], ys: readonly number[], start: "M" | "L" = "M"): string {
  const n = xs.length;
  if (!n) return "";
  let d = `${start}${num(xs[0])},${num(ys[0])}`;
  if (n === 1) return d;
  const m = slopes(xs, ys);
  for (let i = 0; i < n - 1; i++) {
    const dx = (xs[i + 1] - xs[i]) / 3;
    d += `C${num(xs[i] + dx)},${num(ys[i] + dx * m[i])} ${num(xs[i + 1] - dx)},${num(ys[i + 1] - dx * m[i + 1])} ${num(xs[i + 1])},${num(ys[i + 1])}`;
  }
  return d;
}

/**
 * The series a read-out lists at one label, as indices into `values`: highest first, ties by name (`byValue`, where the
 * marks stand in that order: lines and unstacked areas), else as drawn. A series without a point there is left out.
 */
export function readoutOrder(values: readonly (number | undefined)[], names: readonly (string | undefined)[], byValue: boolean): number[] {
  const at = values.flatMap((v, k) => (v === undefined ? [] : [k]));
  if (!byValue) return at;
  return at.sort((a, b) => values[b]! - values[a]! || (names[a] ?? "").localeCompare(names[b] ?? "") || a - b);
}

/** The read-out's text: px. */
export const TIP_FONT = 11.5;
/** Between the read-out and the crosshair, px. */
const TIP_GAP = 10;

/**
 * About how wide a read-out of these rows is (its header, then a swatch, a name and a value per row), to choose its side
 * before it is drawn: the padding, the border, the swatch and the gaps around the widest row.
 */
export function tipWidth(header: string, rows: readonly (readonly [string, string])[]): number {
  const widest = Math.max(labelWidth(header, TIP_FONT), ...rows.map(([name, value]) => 16 + Math.min(160, labelWidth(name, TIP_FONT)) + 12 + labelWidth(value, TIP_FONT)));
  return Math.max(96, Math.ceil(widest) + 18);
}

/**
 * Where the read-out goes beside the crosshair at `x` in a plot `width` wide (without the axis numbers on its right,
 * which it must not cover), as a CSS transform: to its right, and to its left only when it would run past the plot's
 * right edge, so it never covers the pointer; a plot too narrow for either side keeps it inside on the roomier one. The left side is placed by the read-out's own width (100%), not the estimate, so
 * its gap to the crosshair is exact; a transition between the two glides across.
 */
export function tipTransform(x: number, width: number, tipW: number): string {
  if (x + TIP_GAP + tipW <= width) return `translate3d(${num(x + TIP_GAP)}px,0,0)`;
  if (x - TIP_GAP - tipW >= 0) return `translate3d(calc(${num(x - TIP_GAP)}px - 100%),0,0)`;
  const left = x > width / 2 ? x - TIP_GAP - tipW : x + TIP_GAP;
  return `translate3d(${num(Math.max(0, Math.min(width - tipW, left)))}px,0,0)`;
}
