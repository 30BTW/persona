import { useLayoutEffect, useRef, type ComponentPropsWithoutRef, type Ref } from "react";
import { mergeRefs } from "../lib/tap-guard";
import { cx } from "./atoms";

/** Maximum auto-grown height (px) before the field scrolls internally, matching DecisionReply's max-h-28. */
export const DEFAULT_AUTO_TEXTAREA_MAX_HEIGHT = 112;

/**
 * Resizes a `<textarea>` to fit its wrapped content up to `maxHeight`, without collapsing the box while an IME
 * composition is active and while holding its parent's height so the surrounding scroll container does not jump.
 */
export function fitAutoTextarea(
  el: HTMLTextAreaElement,
  value: string,
  composing: boolean,
  maxHeight = DEFAULT_AUTO_TEXTAREA_MAX_HEIGHT,
) {
  if (!value) {
    el.style.height = "";
    return;
  }
  const border = Math.max(0, el.offsetHeight - el.clientHeight);
  if (composing) {
    if (el.scrollHeight > el.clientHeight) {
      el.style.height = `${Math.min(el.scrollHeight + border, maxHeight)}px`;
    }
    return;
  }
  const holder = el.parentElement;
  const held = holder?.style.minHeight ?? "";
  const holderHeight = holder?.getBoundingClientRect().height ?? 0;
  if (holder && holderHeight > 0) holder.style.minHeight = `${holderHeight}px`;
  const top = el.scrollTop;
  el.style.height = "0px";
  const measured = el.scrollHeight;
  el.style.height = measured > 0 ? `${Math.min(measured + border, maxHeight)}px` : "";
  el.scrollTop = top;
  if (holder && holderHeight > 0) holder.style.minHeight = held;
}

export interface AutoGrowingTextareaProps extends Omit<ComponentPropsWithoutRef<"textarea">, "rows" | "value"> {
  value: string;
  composing?: boolean;
  maxHeight?: number;
  /** Optional extra key to force a re-measure (for example when switching pages or ask rounds). */
  resizeKey?: string | number;
  ref?: Ref<HTMLTextAreaElement>;
}

/**
 * Single-row starting, auto-growing multiline textarea for inline card fields.
 * Starts compact (`rows={1}`), grows as the user wraps lines or presses Shift+Enter, and scrolls internally past
 * `maxHeight` so card action rows stay visible on desktop and mobile.
 */
export function AutoGrowingTextarea({
  value,
  composing = false,
  maxHeight = DEFAULT_AUTO_TEXTAREA_MAX_HEIGHT,
  resizeKey,
  className,
  ref,
  ...rest
}: AutoGrowingTextareaProps) {
  const innerRef = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    const el = innerRef.current;
    if (el) fitAutoTextarea(el, value, composing, maxHeight);
  }, [value, composing, maxHeight, resizeKey]);
  return (
    <textarea
      {...rest}
      ref={ref ? mergeRefs(innerRef, ref) : innerRef}
      rows={1}
      value={value}
      className={cx("resize-none overflow-y-auto", className)}
    />
  );
}
