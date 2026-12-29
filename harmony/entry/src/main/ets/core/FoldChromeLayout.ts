import { restingComposerSize } from './ComposerSize';
import { BOOK_HALF_OPEN_DETAIL_MIN_VP, resolveBookModeInspectorWidthVp } from './FoldPosture';
import type { FoldPostureKind } from './FoldPosture';

export { BOOK_HALF_OPEN_DETAIL_MIN_VP, resolveBookModeInspectorWidthVp };

/**
 * Accepts both Harmony's canonical `FoldPostureKind` values and cross-platform posture aliases
 * (`bi_unfolded`, `tablet`) used across iOS parity contracts and test matrices.
 */
export type FoldChromePosture = FoldPostureKind | 'bi_unfolded' | 'tablet';

/** Resting bottom clearance on unfolded foldable split when a bottom home-indicator safe inset is present (`Tokens.spaceL + Tokens.spaceXs`). */
export const UNFOLDED_BOTTOM_CLEARANCE_WITH_INSET_VP = 20;
/** Resting bottom clearance on unfolded foldable split when no bottom safe inset is present (`Tokens.spaceL`). */
export const UNFOLDED_BOTTOM_CLEARANCE_FLAT_VP = 16;
/** Combined top + bottom resting composer stroke+padding inset (`ConversationDecisionDockModel.composerPadding`: 2 + 2 vp). */
export const UNFOLDED_COMPOSER_VERTICAL_INSET_VP = 4;
/** Unified sidebar/rail footer capsule diameter on unfolded foldable split (`Tokens.controlBar` = 44 vp, matching iOS `Theme.Size.tapTarget`). */
export const UNFOLDED_SIDEBAR_FOOTER_CAPSULE_VP = 44;
/** Minimum master column width required for `ShellPeerTitle` + 4-button `shellMenu()` without overflow (`8 + 84 + 4*36 + 3*4 + 8 = 256 vp`). */
export const UNFOLDED_MASTER_HEADER_MIN_WIDTH_VP = 256;

export interface CompactPeerPadding {
  readonly left: number;
  readonly right: number;
}

function finiteNonNegative(value: number): number {
  return Number.isFinite(value) && value > 0 ? value : 0;
}

/**
 * Returns `true` only for unfolded foldable phone postures (`dual_unfolded`, `bi_unfolded`,
 * `trifold_unfolded`, `trifold_angled`, `book_half_open`) when hosted on foldable hardware.
 * Straight phones, folded cover screens, hover tabletop, and non-foldable tablets return `false`.
 */
export function isUnfoldedFoldablePosture(
  foldPosture: FoldChromePosture,
  isFoldable: boolean = true
): boolean {
  if (!isFoldable) return false;
  return (
    foldPosture === 'dual_unfolded' ||
    foldPosture === 'bi_unfolded' ||
    foldPosture === 'trifold_unfolded' ||
    foldPosture === 'trifold_angled' ||
    foldPosture === 'book_half_open'
  );
}

/** Safely converts a positive finite pixel metric into vp (`0` on invalid or non-positive inputs). */
export function safePxToVp(px: number, px2vp: (pixels: number) => number): number {
  if (!Number.isFinite(px) || px <= 0) return 0;
  try {
    const vp = px2vp(px);
    return Number.isFinite(vp) && vp > 0 ? vp : 0;
  } catch (_) {
    return 0;
  }
}

/**
 * Unfolded foldable split resting bottom clearance (`#45404`):
 * returns `max(20, safeBottomVp)` when a bottom home-indicator safe inset is present (`16 vp` otherwise)
 * only when hosted in an unfolded foldable wide split with the software keyboard down.
 * Returns `undefined` for all straight, cover, tabletop, tablet, single-stack, and keyboard-up states
 * so those postures keep their existing bottom padding unchanged.
 */
export function unfoldedBottomClearanceVp(
  foldPosture: FoldChromePosture,
  isWideSplit: boolean,
  keyboardUp: boolean,
  safeBottomVp: number,
  isFoldable: boolean = true
): number | undefined {
  if (!isUnfoldedFoldablePosture(foldPosture, isFoldable) || !isWideSplit || keyboardUp) {
    return undefined;
  }
  const safe = finiteNonNegative(safeBottomVp);
  return safe > 0
    ? Math.max(UNFOLDED_BOTTOM_CLEARANCE_WITH_INSET_VP, safe)
    : UNFOLDED_BOTTOM_CLEARANCE_FLAT_VP;
}

/**
 * Computes the exact vertical offset (`>= 0`) above `unfoldedBottomClearanceVp` needed to align
 * a `44 vp` sidebar/rail footer capsule onto the real resting single-line composer midline
 * (`restingComposerSize(fontScale, false).target + 4 vp` vertical dock inset) across all font scales.
 */
export function unfoldedSidebarMidlineOffsetVp(
  fontScale: number = 1,
  capsuleDiameterVp: number = UNFOLDED_SIDEBAR_FOOTER_CAPSULE_VP
): number {
  const scale = Number.isFinite(fontScale) && fontScale > 0 ? fontScale : 1;
  const composerHeightVp = restingComposerSize(scale, false).target + UNFOLDED_COMPOSER_VERTICAL_INSET_VP;
  const capsule = finiteNonNegative(capsuleDiameterVp) || UNFOLDED_SIDEBAR_FOOTER_CAPSULE_VP;
  return Math.max(0, Math.round(((composerHeightVp - capsule) / 2) * 10) / 10);
}

/**
 * Sidebar / rail footer bottom padding on unfolded foldable split (`#45404`):
 * aligns the 44 vp footer capsules on the real vertical midline of the resting composer at `fontScale`,
 * subtracting any inner footer row bottom padding (`innerBottomVp`) and never dropping below `minSafeInsetVp`.
 * Returns `fallbackBottomVp` on every non-unfolded-split or keyboard-up posture.
 */
export function unfoldedSidebarFooterBottomVp(
  foldPosture: FoldChromePosture,
  isWideSplit: boolean,
  keyboardUp: boolean,
  safeBottomVp: number,
  fallbackBottomVp: number,
  isFoldable: boolean = true,
  innerBottomVp: number = 0,
  minSafeInsetVp: number = 0,
  fontScale: number = 1
): number {
  const clearance = unfoldedBottomClearanceVp(foldPosture, isWideSplit, keyboardUp, safeBottomVp, isFoldable);
  if (clearance !== undefined) {
    const targetTotal = Math.max(
      clearance + unfoldedSidebarMidlineOffsetVp(fontScale, UNFOLDED_SIDEBAR_FOOTER_CAPSULE_VP),
      finiteNonNegative(minSafeInsetVp)
    );
    return Math.max(0, targetTotal - finiteNonNegative(innerBottomVp));
  }
  return fallbackBottomVp;
}

/**
 * Unifies sidebar and collapsed-rail footer capsule diameter to `44 vp` (`Tokens.controlBar`)
 * on unfolded foldable split while preserving `fallbackDiameterVp` elsewhere.
 */
export function unfoldedSidebarFooterCapsuleVp(
  foldPosture: FoldChromePosture,
  isWideSplit: boolean,
  keyboardUp: boolean,
  safeBottomVp: number,
  fallbackDiameterVp: number,
  isFoldable: boolean = true
): number {
  const clearance = unfoldedBottomClearanceVp(foldPosture, isWideSplit, keyboardUp, safeBottomVp, isFoldable);
  return clearance !== undefined ? UNFOLDED_SIDEBAR_FOOTER_CAPSULE_VP : fallbackDiameterVp;
}

/**
 * Right chat composer resting bottom padding on unfolded foldable split (`#45404`):
 * returns `unfoldedBottomClearanceVp` (`20 vp` with inset / `16 vp` flat / `safeBottomVp` if taller)
 * when resting in an unfolded foldable wide split with keyboard down.
 */
export function unfoldedComposerBottomPaddingVp(
  foldPosture: FoldChromePosture,
  isWideSplit: boolean,
  keyboardUp: boolean,
  safeBottomVp: number,
  fallbackBottomVp: number,
  isFoldable: boolean = true
): number {
  const clearance = unfoldedBottomClearanceVp(foldPosture, isWideSplit, keyboardUp, safeBottomVp, isFoldable);
  return clearance !== undefined ? clearance : fallbackBottomVp;
}

/**
 * Ensures the split navigation drag-bar minimum width never narrows below `ShellPeerTitle`'s
 * required `256 vp` header width (both with and without the inspector button) whenever the
 * window can keep `detailMinVp` beside it (`#45424`).
 */
export function resolveSplitMasterMinWidthVp(
  masterMinVp: number,
  masterMaxVp: number,
  detailMinVp: number,
  windowWidthVp: number
): number {
  const baseMin = finiteNonNegative(masterMinVp);
  const maxWidth = finiteNonNegative(masterMaxVp);
  if (maxWidth < UNFOLDED_MASTER_HEADER_MIN_WIDTH_VP) {
    return baseMin;
  }
  const winWidth = finiteNonNegative(windowWidthVp);
  const detailMin = finiteNonNegative(detailMinVp);
  if (winWidth > 0 && winWidth - UNFOLDED_MASTER_HEADER_MIN_WIDTH_VP < detailMin) {
    return baseMin;
  }
  return Math.min(maxWidth, Math.max(baseMin, UNFOLDED_MASTER_HEADER_MIN_WIDTH_VP));
}

/**
 * Computes horizontal clearance around the compact Persona|Agents segmented capsule so center content
 * never overlaps trailing controls (`[Pinned] + [New Chat] + •••`).
 */
export function resolveCompactPeerSegmentPadding(
  fitsCentered: boolean,
  peerActionSize: number,
  gap: number,
  trailingChromeWidth: number
): CompactPeerPadding {
  if (fitsCentered) {
    return { left: 0, right: 0 };
  }
  return {
    left: finiteNonNegative(peerActionSize) + finiteNonNegative(gap),
    right: finiteNonNegative(trailingChromeWidth)
  };
}

/**
 * Deterministic light/dark appearance selector for composer model ink (`#45404`).
 * Honors explicit parent `dark` override when provided, falling back to live `NativeEnvironment.dark`.
 */
export function resolveComposerModelAppearance(
  explicitDark: boolean | undefined,
  envDark: boolean
): boolean {
  return explicitDark !== undefined ? explicitDark : envDark;
}
