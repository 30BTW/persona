import { recordReloadReason, updating } from "./chunk-recovery";

/** A repeated cached import failure gets one full reload per card and tab session. The marker survives that reload;
 *  if the chunk is still unavailable, the card keeps its local Retry instead of entering a reload loop. */
export function reloadCardChunk(key: string) {
  if (updating) return;
  try {
    if (sessionStorage.getItem(key)) return;
    sessionStorage.setItem(key, "1");
  } catch {
    return;
  }
  recordReloadReason("card-chunk");
  location.reload();
}
