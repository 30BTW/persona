import { ClientModel } from './ClientModel';
import { Wire } from './Wire';
import { HttpFailure } from '../platform/HubTransport';
import { parseUsageHoursResponse } from '../core/TokenUsage';
import type { UsageHoursResponse } from '../core/TokenUsage';
import {
  parseMetricsMachines,
  parseResourcesQuotaAccounts
} from '../core/ResourcesCore';
import type {
  ResourcesFleetMachineInput,
  ResourcesQuotaAccountInput
} from '../core/ResourcesCore';
import {
  buildFallbackKnowledgeSummary,
  buildOverviewComputersSummary,
  buildOverviewNeedsYouItems,
  buildOverviewScheduleAndCalendar,
  buildOverviewTokensSummary,
  countOpenOverviewTodos,
  createDemoOverviewSnapshot,
  greetingPeriodForHour,
  isOverviewEndpointUnsupportedStatus,
  normalizeCpuTrendSamples,
  parseAttentionMetricsResponse,
  parseKBStatsResponse,
  parseOverviewDigestResponse,
  parseOverviewInteractionsList,
  parseOverviewMeetingsFromTodayCardData,
  parseOverviewRoutinesList,
  parseOverviewTodosList
} from '../core/OverviewCore';
import type {
  OverviewAttentionMetricsData,
  OverviewCalendarSummary,
  OverviewComputersTileSummary,
  OverviewDigestData,
  OverviewGreetingPeriod,
  OverviewKnowledgeSummary,
  OverviewNeedsYouItem,
  OverviewRawInteraction,
  OverviewRawMeeting,
  OverviewRawRoutine,
  OverviewRawTodo,
  OverviewTokensTileSummary
} from '../core/OverviewCore';

const KB_FALLBACK_KINDS: readonly string[] = ['projects', 'topics', 'docs', 'meetings', 'people', 'events', 'recordings'];

@ObservedV2
export class OverviewModel {
  @Trace loading: boolean = false;
  @Trace greetingPeriod: OverviewGreetingPeriod = greetingPeriodForHour(new Date().getHours());
  @Trace openTodosCount: number = 0;
  @Trace recentNotificationsCount: number = 0;
  @Trace computers: OverviewComputersTileSummary = buildOverviewComputersSummary([]);
  @Trace tokens: OverviewTokensTileSummary = buildOverviewTokensSummary(null, this.computers.fleet, []);
  @Trace knowledge: OverviewKnowledgeSummary | null = null;
  @Trace knowledgeLoaded: boolean = false;
  @Trace calendar: OverviewCalendarSummary = buildOverviewScheduleAndCalendar([], [], []);
  @Trace needsYou: OverviewNeedsYouItem[] = [];
  @Trace digest: OverviewDigestData | null = null;
  @Trace attention: OverviewAttentionMetricsData | null = null;
  @Trace lastLoadedMs: number = 0;

  private loadRevision: number = 0;
  private loadedScope: string = '';

  reset(): void {
    this.loadRevision++;
    this.loadedScope = '';
    this.loading = false;
    this.greetingPeriod = greetingPeriodForHour(new Date().getHours());
    this.openTodosCount = 0;
    this.recentNotificationsCount = 0;
    this.computers = buildOverviewComputersSummary([]);
    this.tokens = buildOverviewTokensSummary(null, this.computers.fleet, []);
    this.knowledge = null;
    this.knowledgeLoaded = false;
    this.calendar = buildOverviewScheduleAndCalendar([], [], []);
    this.needsYou = [];
    this.digest = null;
    this.attention = null;
    this.lastLoadedMs = 0;
  }

  private cachedTodosFromClient(client: ClientModel): OverviewRawTodo[] {
    const out: OverviewRawTodo[] = [];
    for (const row of client.todos) {
      if (!row.id || !row.title) continue;
      const d = row.data();
      const status = (row.state || Wire.text(d, 'status', 'open')).trim().toLowerCase();
      const dueStr = Wire.text(d, 'due_at', Wire.text(d, 'due_date'));
      const dueParsed = dueStr ? Date.parse(dueStr) : Number.NaN;
      out.push({
        id: row.id,
        title: row.title,
        subtitle: row.detail || Wire.text(d, 'summary'),
        status,
        needsYou: Wire.bool(d, 'needs_you') || status === 'waiting_user' || status === 'pending_review',
        dueAtMs: Number.isFinite(dueParsed) ? dueParsed : null,
        allDay: Wire.bool(d, 'all_day') || (/^\d{4}-\d{2}-\d{2}$/.test(dueStr.trim()) && !Wire.has(d, 'due_at')),
        updatedAtMs: 0,
        urgent: Wire.bool(d, 'urgent') || Wire.text(d, 'priority') === 'high'
      });
    }
    return out;
  }

  private cachedInteractionsFromClient(client: ClientModel): OverviewRawInteraction[] {
    const out: OverviewRawInteraction[] = [];
    for (const dec of client.pendingDecisions) {
      if (!dec.id) continue;
      const rawObj = Wire.parse(dec.raw);
      out.push({
        id: dec.id,
        title: dec.prompt || Wire.text(rawObj, 'title') || Wire.text(rawObj, 'tool') || dec.kind,
        subtitle: dec.machine || '',
        kind: dec.kind || 'decision',
        status: dec.status || 'open',
        machineId: dec.machine || '',
        sessionId: dec.session || '',
        urgent: dec.kind === 'approval' || dec.kind === 'permission' || Wire.bool(rawObj, 'blocking'),
        displayOnly: false,
        updatedAtMs: 0
      });
    }
    return out;
  }

  private cachedMeetingsFromClient(client: ClientModel): OverviewRawMeeting[] {
    const out: OverviewRawMeeting[] = [];
    for (const card of client.cards) {
      if (card.kind !== 'today' && !card.kind.includes('calendar') && !card.kind.includes('meeting')) continue;
      const parsed = parseOverviewMeetingsFromTodayCardData(card.data());
      for (const item of parsed) out.push(item);
    }
    return out;
  }

  private cachedMachinesFromClient(client: ClientModel): ResourcesFleetMachineInput[] {
    const rows = client.directoryReady && client.directoryMachines.length > 0
      ? client.directoryMachines
      : client.machines;
    const out: ResourcesFleetMachineInput[] = [];
    for (const row of rows) {
      if (!row.id) continue;
      const d = row.data();
      out.push({
        id: row.id,
        name: row.title || row.id,
        online: Wire.has(d, 'online') ? Wire.bool(d, 'online') : row.state !== 'offline',
        cpuPercent: Math.max(0, Math.min(100, Wire.number(d, 'cpu_percent', 0))),
        cores: Math.max(1, Wire.number(d, 'cores', 1)),
        memoryUsedBytes: Math.max(0, Wire.number(d, 'memory_used', 0)),
        memoryTotalBytes: Math.max(0, Wire.number(d, 'memory_total', 0)),
        memoryPercent: Math.max(0, Math.min(100, Wire.number(d, 'memory_percent', 0))),
        todayTokens: Math.max(0, Wire.number(d, 'today_tokens', 0)),
        platform: Wire.text(d, 'platform')
      });
    }
    return out;
  }

  private extractHttpStatus(err: Object): number {
    if (err instanceof HttpFailure) return err.status;
    const rec = err as Record<string, Object>;
    return typeof rec['status'] === 'number' ? (rec['status'] as number) : 0;
  }

  /**
   * Read-only Morning Overview refresh. Strictly issues `GET` calls only (never `POST .../today`).
   */
  async refresh(client: ClientModel, force: boolean = false): Promise<void> {
    const scope = client.scope();
    const generation = client.connectionGeneration();
    if (this.loadedScope && this.loadedScope !== scope) {
      this.reset();
    }
    this.loadedScope = scope;
    this.greetingPeriod = greetingPeriodForHour(new Date().getHours());

    if (client.demo) {
      const demo = createDemoOverviewSnapshot();
      this.openTodosCount = demo.openTodosCount;
      this.computers = demo.computers;
      this.tokens = demo.tokens;
      this.knowledge = demo.knowledge;
      this.knowledgeLoaded = true;
      this.calendar = demo.calendar;
      this.needsYou = demo.needsYou;
      this.digest = demo.digest;
      this.attention = demo.attention;
      this.recentNotificationsCount = 2;
      this.loading = false;
      this.lastLoadedMs = Date.now();
      return;
    }

    // Populate immediately from client caches so UI feels instantaneous while live GETs run.
    const cachedTodos = this.cachedTodosFromClient(client);
    const cachedMachines = this.cachedMachinesFromClient(client);
    const cachedMeetings = this.cachedMeetingsFromClient(client);
    if (cachedMachines.length > 0 && this.computers.fleet.totalCount === 0) {
      this.computers = buildOverviewComputersSummary(cachedMachines);
      this.tokens = buildOverviewTokensSummary(null, this.computers.fleet, []);
    }
    if (cachedTodos.length > 0 && this.openTodosCount === 0) {
      this.openTodosCount = countOpenOverviewTodos(cachedTodos);
      this.needsYou = buildOverviewNeedsYouItems(this.cachedInteractionsFromClient(client), cachedTodos);
      this.calendar = buildOverviewScheduleAndCalendar(cachedMeetings, cachedTodos, []);
    }

    if (!client.connected) {
      this.loading = false;
      return;
    }
    if (!force && this.loading) return;

    const rev = ++this.loadRevision;
    this.loading = true;
    const stillCurrent = (): boolean => this.loadRevision === rev && client.owns(generation, scope);
    const owners = client.directoryOwners();
    const activeOwners = owners.length > 0 ? owners : [client];

    let liveMachines: ResourcesFleetMachineInput[] = [];
    let cpuTrend: number[] = [];
    let hoursResp: UsageHoursResponse | null = null;
    let quotaAccounts: ResourcesQuotaAccountInput[] = [];
    let liveTodos: OverviewRawTodo[] = cachedTodos;
    let liveInteractions: OverviewRawInteraction[] = this.cachedInteractionsFromClient(client);
    let liveRoutines: OverviewRawRoutine[] = [];
    let nextKnowledge: OverviewKnowledgeSummary | null = this.knowledge;
    let nextKnowledgeLoaded = this.knowledgeLoaded;
    let nextDigest: OverviewDigestData | null = null;
    let nextAttention: OverviewAttentionMetricsData | null = null;
    let nextNotifCount = this.recentNotificationsCount;

    const fleetTask = (async (): Promise<void> => {
      const seen = new Set<string>();
      await Promise.allSettled(activeOwners.map(async (owner: ClientModel): Promise<void> => {
        if (!owner.connected) return;
        const oGen = owner.connectionGeneration();
        const oScope = owner.scope();
        try {
          const raw = await owner.repo().call('/api/v1/metrics', 'GET');
          if (!owner.owns(oGen, oScope) || !stillCurrent()) return;
          for (const m of parseMetricsMachines(raw)) {
            const key = oScope + ':' + m.id;
            if (!seen.has(key)) {
              seen.add(key);
              liveMachines.push(m);
            }
          }
        } catch (_) {}
      }));
      if (!stillCurrent()) return;
      const primaryOnline = liveMachines.find((m: ResourcesFleetMachineInput) => m.online) ?? liveMachines[0];
      if (primaryOnline) {
        try {
          const rawTrend = await client.repo().call('/api/v1/machines/' + encodeURIComponent(primaryOnline.id) + '/metrics?range=24h', 'GET');
          if (stillCurrent()) {
            cpuTrend = normalizeCpuTrendSamples(rawTrend, 24);
          }
        } catch (_) {}
      }
    })();

    const hoursTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/usage/hours?days=1', 'GET');
        if (stillCurrent()) hoursResp = parseUsageHoursResponse(raw);
      } catch (_) {}
    })();

    const windowsTask = Promise.allSettled(activeOwners.map(async (owner: ClientModel): Promise<void> => {
      if (!owner.connected) return;
      const oGen = owner.connectionGeneration();
      const oScope = owner.scope();
      try {
        const raw = await owner.repo().call('/api/v1/usage/windows', 'GET');
        if (!owner.owns(oGen, oScope) || !stillCurrent()) return;
        for (const acc of parseResourcesQuotaAccounts(raw)) {
          quotaAccounts.push(acc);
        }
      } catch (_) {}
    }));

    const kbTask = (async (): Promise<void> => {
      const featureAdvertised = client.features.length === 0 || client.features.includes('kb_stats');
      let tryFallback = !featureAdvertised;
      if (featureAdvertised) {
        try {
          const rawStats = await client.repo().call('/api/v1/kb/stats', 'GET');
          if (!stillCurrent()) return;
          nextKnowledge = parseKBStatsResponse(rawStats);
          nextKnowledgeLoaded = true;
          return;
        } catch (err) {
          const status = this.extractHttpStatus(err as Object);
          if (isOverviewEndpointUnsupportedStatus(status)) {
            tryFallback = true;
          }
        }
      }
      if (tryFallback) {
        const counts: Record<string, number> = {};
        let anySuccess = false;
        await Promise.allSettled(KB_FALLBACK_KINDS.map(async (kind: string): Promise<void> => {
          try {
            const rawList = await client.repo().call('/api/v1/kb/' + kind, 'GET');
            if (!stillCurrent()) return;
            const listObj = rawList as Record<string, Object>;
            const arr = Array.isArray(listObj['items'])
              ? (listObj['items'] as Object[])
              : Array.isArray(listObj[kind])
                ? (listObj[kind] as Object[])
                : [];
            counts[kind] = arr.length;
            anySuccess = true;
          } catch (_) {}
        }));
        if (!stillCurrent()) return;
        if (anySuccess) {
          nextKnowledge = buildFallbackKnowledgeSummary(counts);
          nextKnowledgeLoaded = true;
        }
      }
    })();

    const todosTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/todos', 'GET');
        if (stillCurrent()) liveTodos = parseOverviewTodosList(raw);
      } catch (_) {}
    })();

    const interactionsTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/interactions', 'GET');
        if (stillCurrent()) liveInteractions = parseOverviewInteractionsList(raw);
      } catch (_) {}
    })();

    const routinesTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/tasks', 'GET');
        if (stillCurrent()) liveRoutines = parseOverviewRoutinesList(raw);
      } catch (_) {}
    })();

    const notificationsTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/notifications', 'GET');
        if (!stillCurrent()) return;
        const items = Array.isArray(raw['notifications'])
          ? (raw['notifications'] as Object[])
          : Array.isArray(raw['items'])
            ? (raw['items'] as Object[])
            : [];
        nextNotifCount = items.length;
      } catch (_) {}
    })();

    const digestTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/assistant/overview-digest?axis=category&limit=5', 'GET');
        if (stillCurrent()) nextDigest = parseOverviewDigestResponse(raw);
      } catch (_) {
        // Older hubs return 404/405 -> remain silently null.
      }
    })();

    const attentionTask = (async (): Promise<void> => {
      try {
        const raw = await client.repo().call('/api/v1/overview/attention-metrics', 'GET');
        if (stillCurrent()) nextAttention = parseAttentionMetricsResponse(raw);
      } catch (_) {
        // Older hubs return 404/405 -> remain silently null.
      }
    })();

    await Promise.allSettled([
      fleetTask,
      hoursTask,
      windowsTask,
      kbTask,
      todosTask,
      interactionsTask,
      routinesTask,
      notificationsTask,
      digestTask,
      attentionTask
    ]);
    if (!stillCurrent()) return;

    const finalMachines = liveMachines.length > 0 ? liveMachines : cachedMachines;
    const computersSummary = buildOverviewComputersSummary(finalMachines, cpuTrend);
    this.computers = computersSummary;
    this.tokens = buildOverviewTokensSummary(hoursResp, computersSummary.fleet, quotaAccounts, Date.now());
    this.knowledge = nextKnowledge;
    this.knowledgeLoaded = nextKnowledgeLoaded;
    this.openTodosCount = countOpenOverviewTodos(liveTodos);
    this.needsYou = buildOverviewNeedsYouItems(liveInteractions, liveTodos, 6);
    this.calendar = buildOverviewScheduleAndCalendar(cachedMeetings, liveTodos, liveRoutines, Date.now());
    this.recentNotificationsCount = nextNotifCount;
    this.digest = nextDigest;
    this.attention = nextAttention;
    this.loading = false;
    this.lastLoadedMs = Date.now();
  }
}
