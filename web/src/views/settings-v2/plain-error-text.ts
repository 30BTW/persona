import { errorText } from "../../lib/api";

/** Keep the hub's own sentence for the reader, but drop a trailing diagnostic status tail such as
 *  `(HTTP 500, req-1)` in ASCII or full-width parentheses. zh-Hans and ja templates wrap the detail in
 *  full-width parens, so both bracket forms are accepted. When the whole message is only the status tail,
 *  fall back to the original text so the reader never sees an empty error. */
export function plainErrorText(e: unknown): string {
  const text = errorText(e).trim();
  const withoutStatus = text.replace(/[(（]\s*HTTP\s*\d{3}[^)）]*[)）]\s*$/i, "").trim();
  return withoutStatus || text;
}
