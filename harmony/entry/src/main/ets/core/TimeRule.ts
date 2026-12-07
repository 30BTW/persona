import { supportedInterfaceLocale } from './ClientLocale';

export interface WhenJustNowForm {
  form: 'just_now';
}

export interface WhenUnitsForm {
  form: 'minutes' | 'hours';
  count: number;
}

export interface WhenDateForm {
  form: 'date';
  date: string;
  showsYear: boolean;
}

export type WhenForm = WhenJustNowForm | WhenUnitsForm | WhenDateForm;

export interface CalendarDayParts {
  year: number;
  month: number;
  day: number;
  key: string;
}

const dayFormatterCache = new Map<string, Intl.DateTimeFormat>();
const enDateFormatterCache = new Map<string, Intl.DateTimeFormat>();
const exactFormatterCache = new Map<string, Intl.DateTimeFormat>();

function pad2(value: number): string {
  return value < 10 ? `0${value}` : `${value}`;
}

function getDayFormatter(timeZone?: string): Intl.DateTimeFormat {
  const tzKey = timeZone ? timeZone.trim() : '';
  let cached = dayFormatterCache.get(tzKey);
  if (!cached) {
    const options: Intl.DateTimeFormatOptions = {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit'
    };
    if (tzKey) options.timeZone = tzKey;
    cached = new Intl.DateTimeFormat('en-CA', options);
    dayFormatterCache.set(tzKey, cached);
  }
  return cached;
}

function getEnDateFormatter(showsYear: boolean, timeZone?: string): Intl.DateTimeFormat {
  const tzKey = timeZone ? timeZone.trim() : '';
  const cacheKey = `${tzKey}|${showsYear ? 'y' : 'n'}`;
  let cached = enDateFormatterCache.get(cacheKey);
  if (!cached) {
    const options: Intl.DateTimeFormatOptions = {
      month: 'short',
      day: 'numeric'
    };
    if (showsYear) options.year = 'numeric';
    if (tzKey) options.timeZone = tzKey;
    cached = new Intl.DateTimeFormat('en-US', options);
    enDateFormatterCache.set(cacheKey, cached);
  }
  return cached;
}

function getExactFormatter(localeTag: string, timeZone?: string, hour12?: boolean): Intl.DateTimeFormat {
  const tzKey = timeZone ? timeZone.trim() : '';
  const cacheKey = `${localeTag}|${tzKey}|${hour12 === undefined ? 'auto' : hour12 ? '12' : '24'}`;
  let cached = exactFormatterCache.get(cacheKey);
  if (!cached) {
    const options: Intl.DateTimeFormatOptions = {
      year: 'numeric',
      month: localeTag.startsWith('en') ? 'short' : 'numeric',
      day: 'numeric',
      hour: 'numeric',
      minute: '2-digit'
    };
    if (hour12 !== undefined) options.hour12 = hour12;
    if (tzKey) options.timeZone = tzKey;
    cached = new Intl.DateTimeFormat(localeTag, options);
    exactFormatterCache.set(cacheKey, cached);
  }
  return cached;
}

/** Parse ISO-8601 string or epoch milliseconds into finite UTC epoch milliseconds. */
export function parseTimeMs(value: string | number | undefined | null): number {
  if (typeof value === 'number') {
    return Number.isFinite(value) ? value : Number.NaN;
  }
  if (typeof value !== 'string') return Number.NaN;
  const trimmed = value.trim();
  if (!trimmed) return Number.NaN;
  return Date.parse(trimmed);
}

/** Extract calendar year/month/day (and YYYY-MM-DD key) in the target timezone. */
export function calendarDayInZone(isoOrMs: string | number, timeZone?: string): CalendarDayParts | null {
  const ms = parseTimeMs(isoOrMs);
  if (!Number.isFinite(ms)) return null;
  const date = new Date(ms);
  try {
    const parts = getDayFormatter(timeZone).formatToParts(date);
    let year = 0;
    let month = 0;
    let day = 0;
    for (let i = 0; i < parts.length; i += 1) {
      const part = parts[i];
      if (part.type === 'year') year = Number.parseInt(part.value, 10);
      else if (part.type === 'month') month = Number.parseInt(part.value, 10);
      else if (part.type === 'day') day = Number.parseInt(part.value, 10);
    }
    if (year > 0 && month > 0 && day > 0) {
      return {
        year,
        month,
        day,
        key: `${year}-${pad2(month)}-${pad2(day)}`
      };
    }
  } catch {
    // Fallback below uses local calendar getters if an invalid timezone tag is passed.
  }
  const year = date.getFullYear();
  const month = date.getMonth() + 1;
  const day = date.getDate();
  return {
    year,
    month,
    day,
    key: `${year}-${pad2(month)}-${pad2(day)}`
  };
}

/** Calendar day string YYYY-MM-DD in optional IANA timezone, or empty string on invalid time. */
export function localCalendarDayKey(isoOrMs: string | number, timeZone?: string): string {
  const parts = calendarDayInZone(isoOrMs, timeZone);
  return parts ? parts.key : '';
}

/** Compute the canonical When form matching spec/fixtures/time-rule/README.md. */
export function whenForm(
  atIsoOrMs: string | number,
  nowIsoOrMs: string | number = Date.now(),
  timeZone?: string
): WhenForm | null {
  const atMs = parseTimeMs(atIsoOrMs);
  const nowMs = parseTimeMs(nowIsoOrMs);
  if (!Number.isFinite(atMs) || !Number.isFinite(nowMs)) return null;

  const atDay = calendarDayInZone(atMs, timeZone);
  const nowDay = calendarDayInZone(nowMs, timeZone);
  if (!atDay || !nowDay) return null;

  if (atDay.key !== nowDay.key) {
    return {
      form: 'date',
      date: atDay.key,
      showsYear: atDay.year !== nowDay.year
    };
  }

  const seconds = Math.round((nowMs - atMs) / 1000);
  if (seconds < 45) {
    return { form: 'just_now' };
  }

  const minutes = Math.round(seconds / 60);
  if (minutes < 60) {
    return { form: 'minutes', count: Math.max(1, minutes) };
  }

  const hours = Math.min(23, Math.max(1, Math.round(seconds / 3600)));
  return { form: 'hours', count: hours };
}

/** Format a calendar date with optional year for supported UI locales. */
export function formatWhenDate(
  atIsoOrMs: string | number,
  showsYear: boolean,
  locale: string = 'en',
  timeZone?: string
): string {
  const ms = parseTimeMs(atIsoOrMs);
  const day = calendarDayInZone(ms, timeZone);
  if (!Number.isFinite(ms) || !day) return '';
  const lang = supportedInterfaceLocale(locale);
  if (lang === 'zh-Hans' || lang === 'ja') {
    return showsYear
      ? `${day.year}年${day.month}月${day.day}日`
      : `${day.month}月${day.day}日`;
  }
  try {
    return getEnDateFormatter(showsYear, timeZone).format(new Date(ms));
  } catch {
    return day.key;
  }
}

/** Render the canonical When form into localized UI copy (en, zh-Hans, ja). */
export function formatWhen(
  atIsoOrMs: string | number,
  nowIsoOrMs: string | number = Date.now(),
  locale: string = 'en',
  timeZone?: string
): string {
  const form = whenForm(atIsoOrMs, nowIsoOrMs, timeZone);
  if (!form) return '';
  const lang = supportedInterfaceLocale(locale);
  if (form.form === 'just_now') {
    if (lang === 'zh-Hans') return '刚刚';
    if (lang === 'ja') return 'たった今';
    return 'Just now';
  }
  if (form.form === 'date') {
    return formatWhenDate(atIsoOrMs, form.showsYear, lang, timeZone);
  }
  if (form.form === 'minutes') {
    if (lang === 'zh-Hans') return `${form.count} 分钟前`;
    if (lang === 'ja') return `${form.count}分前`;
    return form.count === 1 ? '1 minute ago' : `${form.count} minutes ago`;
  }
  if (lang === 'zh-Hans') return `${form.count} 小时前`;
  if (lang === 'ja') return `${form.count}時間前`;
  return form.count === 1 ? '1 hour ago' : `${form.count} hours ago`;
}

/** Render calendar section heading ("Today" for today, localized date for prior days). */
export function formatDayHeading(
  dayIsoOrMs: string | number,
  nowIsoOrMs: string | number = Date.now(),
  locale: string = 'en',
  todayLabel: string = 'Today',
  timeZone?: string
): string {
  const atDay = calendarDayInZone(dayIsoOrMs, timeZone);
  const nowDay = calendarDayInZone(nowIsoOrMs, timeZone);
  if (!atDay) return '';
  if (nowDay && atDay.key === nowDay.key) {
    return todayLabel;
  }
  const showsYear = nowDay ? atDay.year !== nowDay.year : false;
  return formatWhenDate(dayIsoOrMs, showsYear, locale, timeZone);
}

/** Format full date and minute-precision time for Details sheet and accessibility text. */
export function formatWhenExact(
  atIsoOrMs: string | number,
  locale: string = 'en',
  timeZone?: string
): string {
  const ms = parseTimeMs(atIsoOrMs);
  if (!Number.isFinite(ms)) return '';
  const date = new Date(ms);
  const lang = supportedInterfaceLocale(locale);
  if (lang === 'zh-Hans' || lang === 'ja') {
    const day = calendarDayInZone(ms, timeZone);
    if (!day) return '';
    try {
      const hmFormatter = getExactFormatter('en-GB', timeZone, false);
      const parts = hmFormatter.formatToParts(date);
      let hour = '';
      let minute = '';
      for (let i = 0; i < parts.length; i += 1) {
        if (parts[i].type === 'hour') hour = parts[i].value;
        else if (parts[i].type === 'minute') minute = parts[i].value;
      }
      if (hour && minute) {
        return `${day.year}年${day.month}月${day.day}日 ${hour.padStart(2, '0')}:${minute.padStart(2, '0')}`;
      }
    } catch {
      // Fallback below uses local time components.
    }
    return `${day.year}年${day.month}月${day.day}日 ${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
  }
  try {
    return getExactFormatter('en-US', timeZone).format(date);
  } catch {
    return date.toISOString();
  }
}

export interface WhenAheadForm {
  readonly unit: 'seconds' | 'minutes' | 'hours' | 'days';
  readonly count: number;
}

/** Future countdown classification matching iOS `WhenText.ahead` (#25127). Returns `null` when missing or past. */
export function whenAheadForm(
  atIsoOrMs: string | number | undefined | null,
  nowIsoOrMs: string | number = Date.now()
): WhenAheadForm | null {
  if (atIsoOrMs === undefined || atIsoOrMs === null || atIsoOrMs === '') return null;
  const atMs = parseTimeMs(atIsoOrMs);
  const nowMs = parseTimeMs(nowIsoOrMs);
  if (!Number.isFinite(atMs) || !Number.isFinite(nowMs) || atMs <= nowMs) return null;
  const seconds = Math.max(1, Math.round((atMs - nowMs) / 1000));
  if (seconds < 60) return { unit: 'seconds', count: seconds };
  if (seconds < 3600) return { unit: 'minutes', count: Math.max(1, Math.round(seconds / 60)) };
  if (seconds < 86400) return { unit: 'hours', count: Math.max(1, Math.round(seconds / 3600)) };
  return { unit: 'days', count: Math.max(1, Math.round(seconds / 86400)) };
}

/** Formats a future deadline / reset timestamp as short countdown ("in 3 hr."), empty if not ahead. */
export function formatWhenAhead(
  atIsoOrMs: string | number | undefined | null,
  locale: string = 'en',
  nowIsoOrMs: string | number = Date.now()
): string {
  const form = whenAheadForm(atIsoOrMs, nowIsoOrMs);
  if (!form) return '';
  const lang = supportedInterfaceLocale(locale);
  if (lang === 'zh-Hans') {
    const unitText = form.unit === 'seconds' ? '秒' : form.unit === 'minutes' ? '分钟' : form.unit === 'hours' ? '小时' : '天';
    return `${form.count} ${unitText}后`;
  }
  if (lang === 'ja') {
    const unitText = form.unit === 'seconds' ? '秒' : form.unit === 'minutes' ? '分' : form.unit === 'hours' ? '時間' : '日';
    return `${form.count}${unitText}後`;
  }
  if (form.unit === 'seconds') return `in ${form.count} sec.`;
  if (form.unit === 'minutes') return `in ${form.count} min.`;
  if (form.unit === 'hours') return `in ${form.count} hr.`;
  return form.count === 1 ? 'in 1 day' : `in ${form.count} days`;
}

export type PromptCacheTtl = 'five_minutes' | 'one_hour' | 'unreported';

export interface PromptCacheInfo {
  readonly expiresAt: string;
  readonly expiresAtMs: number;
  readonly rewriteTokens: number;
  readonly ttl: PromptCacheTtl;
}

export interface PromptCachePriceRates {
  readonly cacheReadPerMillion?: number | null;
  readonly cacheWritePerMillion?: number | null;
  readonly cacheWrite1hPerMillion?: number | null;
}

/** Parses `session.prompt_cache` into validated fields; unparseable `expires_at` returns `null` (#24577). */
export function parsePromptCache(sessionData: Record<string, Object> | undefined | null): PromptCacheInfo | null {
  if (!sessionData || typeof sessionData !== 'object') return null;
  const raw = sessionData['prompt_cache'];
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const rec = raw as Record<string, Object>;
  const expiresAt = typeof rec['expires_at'] === 'string' ? (rec['expires_at'] as string).trim() : '';
  if (!expiresAt) return null;
  const expiresAtMs = Date.parse(expiresAt);
  if (!Number.isFinite(expiresAtMs)) return null;
  const tokensRaw = rec['rewrite_tokens'];
  const rewriteTokens = typeof tokensRaw === 'number' && Number.isFinite(tokensRaw) && tokensRaw > 0
    ? Math.floor(tokensRaw)
    : 0;
  if (rewriteTokens <= 0) return null;
  const ttlRaw = typeof rec['ttl'] === 'string' ? (rec['ttl'] as string).trim() : '';
  const ttl: PromptCacheTtl = ttlRaw === 'five_minutes' || ttlRaw === 'one_hour' ? ttlRaw : 'unreported';
  return { expiresAt, expiresAtMs, rewriteTokens, ttl };
}

/** Returns true strictly at or after `cache.expiresAtMs` (`#24577`: never before). */
export function isPromptCacheExpired(cache: PromptCacheInfo | null | undefined, nowMs: number = Date.now()): boolean {
  if (!cache || !Number.isFinite(cache.expiresAtMs) || !Number.isFinite(nowMs)) return false;
  return nowMs >= cache.expiresAtMs;
}

export function promptCacheExtraUsd(cache: PromptCacheInfo, rates: PromptCachePriceRates | undefined | null): number | null {
  if (!rates || cache.rewriteTokens <= 0) return null;
  const readRate = rates.cacheReadPerMillion;
  const writeRate = cache.ttl === 'one_hour'
    ? (rates.cacheWrite1hPerMillion ?? rates.cacheWritePerMillion)
    : rates.cacheWritePerMillion;
  if (typeof readRate !== 'number' || !Number.isFinite(readRate) || readRate < 0) return null;
  if (typeof writeRate !== 'number' || !Number.isFinite(writeRate) || writeRate < 0) return null;
  const m = cache.rewriteTokens / 1_000_000;
  return Math.max(0, writeRate * m - readRate * m);
}

export function formatPromptCacheTokens(tokens: number): string {
  const n = Math.max(0, Math.round(tokens));
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(1).replace(/\.0$/, '')}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1).replace(/\.0$/, '')}M`;
  if (n >= 1_000) return `${Math.round(n / 1_000)}K`;
  return String(n);
}

export function promptCacheLeadKey(ttl: PromptCacheTtl): string {
  if (ttl === 'five_minutes') return 'chat_prompt_cache_five_minutes';
  if (ttl === 'one_hour') return 'chat_prompt_cache_one_hour';
  return 'chat_prompt_cache_unreported';
}

export function promptCacheDismissStorageKey(target: string): string {
  return 'prompt-cache-dismissed:' + target;
}
