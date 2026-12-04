import type { UserMessage } from "./turns";

export interface InternalCardReview {
  source: string;
}

// Canonical routed-card prompts from server/internal/prompts/assistant/routed_card.md across en, zh-Hans, and ja,
// with optional leading @mention prefix.
const ROUTED_CARD_PATTERNS: readonly RegExp[] = [
  /^(?:@\S+\s+)?请审核这张内部卡片[（(]([^）)]+)[）)]/u, // i18n-ignore: canonical server routed_card prompt
  /^(?:@\S+\s+)?(?:Non-owner card|Card)\s*\(([^)]+)\)\s*routed to you for a decision\./i,
  /^(?:@\S+\s+)?この内部カード[（(]([^）)]+)[）)]を審査してください/u, // i18n-ignore: canonical server routed_card prompt
];

/** Detects a background internal card-review turn routed into Main chat so it can fold into a compact activity row. */
export function parseInternalCardReview(user: Pick<UserMessage, "text" | "injected"> | undefined): InternalCardReview | null {
  if (!user) return null;
  const candidate = (user.text || user.injected?.line || "").trim();
  if (!candidate) return null;
  for (const pattern of ROUTED_CARD_PATTERNS) {
    const match = pattern.exec(candidate);
    if (match?.[1]) return { source: match[1].trim() };
  }
  return null;
}
