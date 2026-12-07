import type { Execution, PublicMessage, PublicPage as BasePublicPage } from "../src/sharing/types";

export type { Execution };
export type PublicShareMessage = PublicMessage;

export interface PublicSharePage extends Omit<BasePublicPage, "expires_at" | "messages"> {
  messages: PublicShareMessage[];
  /** Optional expiry timestamp; omitted or empty when a share has no expiry. */
  expires_at?: string;
  /** Display title stored on the share record. */
  title?: string;
  /** Agent/runtime identifier (e.g. "claude", "codex"). */
  agent?: string;
  /** Human-readable agent/runtime display label. */
  agent_label?: string;
  /** Optional model name captured on the share record. */
  model?: string;
  /** Share creation timestamp. */
  created_at?: string;
  /** Total messages in the share across all pages. */
  total_messages?: number;
}
