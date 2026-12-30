import type { FetchAdapter } from "@persona/extension/ui";
import { lists, settings, topicID, resolveZone, type Settings, type HotTopic, type Topic } from "./model.ts";
import { parseFeed } from "./feed.ts";
import { parseTopic } from "./topic.ts";
import { Site, ReadError, limits, errorText, type Reading, type SiteOptions } from "./site.ts";
import { textsFor } from "./i18n.ts";
import { InputError } from "./errors.ts";
export { ReadError, limits, errorText } from "./site.ts";
export type Listing = Reading<HotTopic[]>;
export type Thread = Reading<Topic>;
/** One instance per Program; connector, tools and every page share the same queue/cache/status. */
export class LinuxDo {
  readonly config: Settings;
  readonly site: Site;
  readonly now: () => number;
  private statusSeq = 0;
  private lastOKSeq = 0;
  private lastOK = 0;
  private lastErr?: ReadError;
  constructor(fetch: FetchAdapter, config: unknown = {}, readonly timezone = "Local", readonly locale = "", options: SiteOptions = {}) {
    this.config = settings(config, timezone); this.site = new Site(fetch, options); this.now = this.site.now;
  }
  private recordStatus(seq: number, at: number, error?: ReadError) {
    if (seq <= 0 || error?.code === "gone") return;
    if (!error) {
      if (seq > this.lastOKSeq) { this.lastOKSeq = seq; this.lastOK = at; }
      if (seq > this.statusSeq) { this.statusSeq = seq; this.lastErr = undefined; }
      return;
    }
    if (seq > this.statusSeq) { this.statusSeq = seq; this.lastErr = error; }
  }
  private async read<T>(read: () => Promise<Reading<T>>, signal?: AbortSignal): Promise<Reading<T>> {
    try {
      const reading = await read();
      // Even an already-resolved cache hit yields at await. Cancellation in that
      // window must not return data, clear a failure or advance last_sync.
      signal?.throwIfAborted();
      if (reading.stale) this.recordStatus(reading.seq ?? 0, 0, reading.stale);
      else if (reading.live) this.recordStatus(reading.seq ?? 0, reading.at);
      return reading;
    } catch (error) {
      signal?.throwIfAborted();
      if (error instanceof ReadError && error.code !== "gone") this.recordStatus(error.seq ?? 0, 0, error);
      throw error;
    }
  }
  listing(list: string, refresh = false, signal?: AbortSignal): Promise<Listing> {
    if (!Object.hasOwn(lists, list)) return Promise.reject(new InputError("invalidList"));
    return this.read(() => this.site.get(lists[list as keyof typeof lists], refresh ? 0 : limits.list, parseFeed, signal), signal);
  }
  thread(value: unknown, signal?: AbortSignal): Promise<Thread> {
    const id = topicID(value);
    return this.read(() => this.site.get(`/t/topic/${id}.json`, limits.topic, raw => {
      const topic = parseTopic(raw); if (topic.id === "0" || !topic.posts.length) throw new ReadError("gone");
      return topic;
    }, signal), signal);
  }
  zone(request?: string) { return resolveZone(this.config.tz || request || this.timezone); }
  status(locale = this.locale) {
    const t = textsFor(locale), fail = this.lastErr;
    return { state: fail?.code === "rate" ? "rate_limited" : fail ? "error" : "ok", account: t.account,
      ...(this.lastOK ? { last_sync: new Date(this.lastOK).toISOString() } : {}),
      ...(fail ? { error: errorText(fail, locale) } : {}), ...(fail?.code === "challenge" ? { guide: [t.guide] } : {}) };
  }
}
