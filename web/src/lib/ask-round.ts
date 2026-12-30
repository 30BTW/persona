// Exact RFC3339 ask-round timestamp parsing, canonicalization, and comparison (preserving sub-millisecond precision).
// Kept pure and lightweight so card-drafts and DecisionReply agree on ask round identity across timezone and
// trailing-zero representations (e.g. `2026-12-30T10:00:00Z` vs `2026-12-30T18:00:00.000+08:00`).

const RFC3339 = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:([Zz])|([+-])(\d{2}):(\d{2}))$/;

function parseRFC3339(raw: string): { sec: number; frac: string } | undefined {
  const m = RFC3339.exec(raw);
  if (!m) return undefined;
  const year = Number(m[1]);
  const month = Number(m[2]);
  const day = Number(m[3]);
  const hour = Number(m[4]);
  const minute = Number(m[5]);
  const second = Number(m[6]);
  if (month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59) return undefined;
  let offsetMin = 0;
  if (!m[8]) {
    const offH = Number(m[10]);
    const offM = Number(m[11]);
    if (offH > 23 || offM > 59) return undefined;
    offsetMin = (m[9] === "+" ? 1 : -1) * (offH * 60 + offM);
  }
  const utcMs = Date.UTC(year, month - 1, day, hour, minute, second);
  const check = new Date(utcMs);
  if (
    check.getUTCFullYear() !== year
    || check.getUTCMonth() !== month - 1
    || check.getUTCDate() !== day
  ) {
    return undefined;
  }
  return { sec: utcMs / 1000 - offsetMin * 60, frac: (m[7] ?? "").replace(/0+$/, "") };
}

/** Compare two ask round timestamps by exact instant (preserving sub-millisecond precision). */
export function sameAskRound(a?: string, b?: string): boolean {
  if (!a || !b) return false;
  if (a === b) return true;
  const pa = parseRFC3339(a);
  const pb = parseRFC3339(b);
  if (!pa || !pb) return false;
  return pa.sec === pb.sec && pa.frac === pb.frac;
}

/** Canonical storage/version key for an RFC3339 ask round (UTC instant with minimal fractional digits);
 *  falls back verbatim when a non-RFC3339 round token is given. */
export function canonicalAskRound(raw: string): string {
  const parsed = parseRFC3339(raw);
  if (!parsed) return raw;
  const base = new Date(parsed.sec * 1000).toISOString().slice(0, 19);
  return parsed.frac ? `${base}.${parsed.frac}Z` : `${base}Z`;
}
