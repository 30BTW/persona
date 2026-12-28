import type { ActiveHubRecording } from './SupervisionFleet';
import type { TranscriptRow } from './TranscriptSearch';

/**
 * Deterministic 32-bit FNV-1a digest rendered as an 8-character lowercase hex string.
 * Used to distinguish same-length text edits in `Repeat` virtualized row keys without storing full body text in keys.
 */
export function fnv1a32Hex(text: string): string {
  let hash = 0x811c9dc5;
  for (let i = 0; i < text.length; i++) {
    hash ^= text.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash.toString(16).padStart(8, '0');
}

/**
 * `Repeat.key` for active Hub recordings (`KnowledgeWorkspacePage.activeOtherRecordings`).
 * Includes mutable `name`, `device`, `startedAtMs`, and `stopping` state so `/recordings?now=1`
 * title updates and stop-state transitions re-render immediately without 1Hz row teardown from live seconds ticks.
 */
export function activeRecordingRepeatKey(item: ActiveHubRecording, stopping: boolean = false): string {
  return `${item.id}|n=${item.name.length}:${item.name}|d=${item.device.length}:${item.device}|t=${item.startedAtMs}|s=${stopping ? 1 : 0}`;
}

/**
 * `Repeat.key` for local device recordings (`KnowledgeWorkspacePage.visibleLocalEntries`).
 * Includes mutable `title`, `duration`, timestamps, capture/transcription/upload/server status, and `revision`
 * so stopping or editing a recording updates its rendered duration, title, and state immediately.
 */
export function localRecordingRepeatKey(
  id: string,
  title: string,
  duration: number,
  startedAt: string,
  endedAt: string,
  captureState: string,
  transcriptionState: string,
  uploadState: string,
  serverStatus: string,
  revision: number
): string {
  return `${id}|t=${title.length}:${title}|d=${duration}|st=${startedAt}|en=${endedAt}|cs=${captureState}|ts=${transcriptionState}|us=${uploadState}|sv=${serverStatus}|r=${revision}`;
}

/**
 * `Repeat.key` for recording transcript rows (`KnowledgeWorkspacePage.activeTranscriptShownRows`).
 * Includes mutable `clock`, `speaker`, `bookmark`, `text.length`, and FNV-1a content hash so detail
 * refreshes never retain stale cached virtualized rows.
 */
export function transcriptRowRepeatKey(line: TranscriptRow): string {
  return `${line.id}|c=${line.clock}|sp=${line.speaker.length}:${line.speaker}|b=${line.bookmark ? 1 : 0}|len=${line.text.length}|h=${fnv1a32Hex(line.text)}`;
}
