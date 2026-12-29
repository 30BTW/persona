import { fileTagPattern } from "./compat.js";

// Match the literal truncation notice in saved transcripts.
const NAV_CLIPPED_NOTE_RE = /\n?…（已截断(?:，点开看全文)?，共 \d+ 字节）/g;
const NAV_INDEX_META_RE = /<ADDITIONAL_METADATA\b[^<>]*>[\s\S]*?(?:<\/ADDITIONAL_METADATA>|$)/gi;
const NAV_INDEX_FEEDBACK_RE = /<persona-view-errors\b[^<>]*>[\s\S]*?(?:<\/persona-view-errors>|$)/gi;
const NAV_INDEX_REMINDER_RE = /<system-reminder\b[^<>]*>[\s\S]*?(?:<\/system-reminder>|$)/gi;
const NAV_INDEX_COMMENT_RE = /<!--[\s\S]*?(?:-->|$)/g;
const NAV_INDEX_PHOTO_RE = /<attached_images>[\s\S]*?(?:<\/attached_images>|$)/gi;
const NAV_INDEX_FILE_RE = new RegExp(`<${fileTagPattern}\\b[^<>]*(?:>|$)(?:\\s*<\\/${fileTagPattern}>)?`, "gi");
const NAV_INDEX_INLINE_IMG_RE = /!\[(?:[^\]!\r\n]|!(?!\[))*\](?:\([^\r\n)]*(?:\)|$)|\[[^\]\r\n]*\])|<img\b[^<>]*(?:>|$)/gi;
const NAV_INDEX_DATA_IMG_RE = /\bdata:image\/[^\s<>'")]+/gi;
const NAV_REPLY_PLACEHOLDERS = new Set(["no response requested", "(no content)", "no content", "[no content]"]);

export function safeSliceUtf16(s, maxLen) {
  if (typeof s !== "string" || s.length <= maxLen) return s;
  let end = maxLen;
  const code = s.charCodeAt(end - 1);
  if (code >= 0xD800 && code <= 0xDBFF) end--;
  return s.slice(0, end);
}

export function navExtractIndexProse(raw) {
  if (typeof raw !== "string" || !raw.trim()) return "";
  let cleaned = raw;
  if (cleaned.includes("…（已截断")) cleaned = cleaned.replace(NAV_CLIPPED_NOTE_RE, "");
  if (cleaned.includes("<")) {
    const low = cleaned.toLowerCase();
    if (low.includes("<additional_metadata")) cleaned = cleaned.replace(NAV_INDEX_META_RE, "");
    if (low.includes("<persona-view-errors")) cleaned = cleaned.replace(NAV_INDEX_FEEDBACK_RE, "");
    if (low.includes("<system-reminder")) cleaned = cleaned.replace(NAV_INDEX_REMINDER_RE, "");
    if (low.includes("<attached_images>")) cleaned = cleaned.replace(NAV_INDEX_PHOTO_RE, "");
    if (low.includes("-file")) cleaned = cleaned.replace(NAV_INDEX_FILE_RE, "");
    if (cleaned.includes("<!--")) cleaned = cleaned.replace(NAV_INDEX_COMMENT_RE, "");
  }
  const lines = cleaned.split(/\r?\n/);
  const kept = [];
  let fenceChar = "";
  let fenceLen = 0;
  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trimStart();
    if (!fenceChar) {
      const m = /^(`{3,}|~{3,})/.exec(trimmed);
      if (m) {
        fenceChar = m[1][0];
        fenceLen = m[1].length;
        continue;
      }
      kept.push(lines[i]);
    } else {
      const closeRe = fenceChar === "`" ? /^`+\s*$/ : /^~+\s*$/;
      if (closeRe.test(trimmed) && trimmed.trimEnd().length >= fenceLen) {
        fenceChar = "";
        fenceLen = 0;
      }
    }
  }
  let joined = kept.join("\n");
  if (joined.includes("![") || joined.includes("<")) joined = joined.replace(NAV_INDEX_INLINE_IMG_RE, " ");
  if (joined.includes(":")) joined = joined.replace(NAV_INDEX_DATA_IMG_RE, " ");
  const prose = joined.replace(/\s+/g, " ").trim();
  if (!prose) return "";
  let end = prose.length;
  while (end > 0 && ".。!！ ".includes(prose[end - 1])) end--;
  return end <= 24 && NAV_REPLY_PLACEHOLDERS.has(prose.slice(0, end).toLowerCase()) ? "" : prose;
}

export function boundNavAnswerText(raw, prose, maxLen) {
  if (raw.length <= maxLen) return raw;
  const head = safeSliceUtf16(raw, maxLen);
  return navExtractIndexProse(head) ? head : safeSliceUtf16(prose, maxLen);
}
