declare module "*/map.js" {
  type TurnStep = import("../turn-lifecycle.js").TurnStep;
  export function completedReply(step: TurnStep): step is TurnStep & { content: string };
  export function cleanUserText(value: unknown): string;
  export function isCompactCommand(value: string): boolean;
  export function modelWork(step: TurnStep): unknown;
  export function readTranscriptAsync(brainDir: string, full?: boolean): Promise<{ steps: readonly TurnStep[]; compact: boolean }>;
}

declare module "*/media-guard.js" {
  export function inspectImage(data: Buffer): { ok: boolean };
}

declare module "*/runtime-sdk/lib/compat.js" {
  export function findLeadingContextBlocks(text: string): { blocks: { start: number; end: number; attrs: string }[] };
  export function contextWrapped(text: string): boolean;
}

declare module "*/background.js" {
  export const nonDaemonShell: unique symbol;
}
