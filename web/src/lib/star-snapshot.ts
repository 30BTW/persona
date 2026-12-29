import { sha256HexSync } from "./sha256";

// Iterate Unicode code points like the manager's rune limit. Keep whitespace
// at the cut and count the hidden suffix even for an already clipped snapshot.
export function starSnapshot(raw: string, omitted = 0) {
  let text = "", count = 0;
  for (const point of raw) {
    if (point === "\0") continue;
    if (count++ < 4000) text += point;
    else omitted++;
  }
  return { text, omitted_chars: omitted };
}

// A consistency check after establishing identity. Keep existing short links readable.
export function snapshotDigest(text: string, omitted = 0) {
  return sha256HexSync(omitted ? JSON.stringify([text, omitted]) : text.trim());
}
