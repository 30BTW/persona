import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && !/\.[a-zA-Z0-9]+$/.test(specifier) && context.parentURL) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) {
          return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (url.endsWith('.ets')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(raw)
      };
    }
    return nextLoad(url, context);
  }
});

const sidebarNav = await import('../entry/src/main/ets/core/SidebarNavigation.ts');
const tokenUsage = await import('../entry/src/main/ets/core/TokenUsage.ts');
const resourcesCore = await import('../entry/src/main/ets/core/ResourcesCore.ts');
const overviewCore = await import('../entry/src/main/ets/core/OverviewCore.ts');

const ETS_ROOT = new URL('../entry/src/main/ets/', import.meta.url);
const RES_ROOT = new URL('../entry/src/main/resources/', import.meta.url);

function readEts(relPath) {
  return readFileSync(new URL(relPath, ETS_ROOT), 'utf8');
}

function readJson(relPath) {
  return JSON.parse(readFileSync(new URL(relPath, RES_ROOT), 'utf8'));
}

function extractPlaceholders(str) {
  return (str.match(/\{[a-zA-Z0-9_]+\}/g) || []).sort();
}

test('SidebarNavigation: overview and resources canonical keys, aliases, validation, and deduplication', () => {
  assert.equal(sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS[0], 'home');
  assert.equal(sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS[1], 'overview');
  assert.equal(sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS.includes('resources'), true);
  assert.equal(sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS.includes('devices'), false);
  assert.equal(sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS.includes('token_usage'), false);
  assert.equal(sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS.includes('notifications'), false);

  assert.equal(sidebarNav.TOP_SIDEBAR_KEYS.has('overview'), true);
  assert.equal(sidebarNav.TOP_SIDEBAR_KEYS.has('home'), true);
  assert.equal(sidebarNav.TOP_SIDEBAR_KEYS.has('inbox'), true);
  assert.equal(sidebarNav.TOP_SIDEBAR_KEYS.has('todos'), true);

  // Server navigation.go pattern parity: every default Harmony sidebar key must be wire-valid
  for (const k of sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS) {
    assert.equal(sidebarNav.isValidNavigationPageKey(k), true, `invalid key: ${k}`);
  }

  // Bidirectional aliases
  assert.equal(sidebarNav.canonicalSidebarPageKey('persona'), 'home');
  assert.equal(sidebarNav.canonicalSidebarPageKey('todo'), 'todos');
  assert.equal(sidebarNav.canonicalSidebarPageKey('overview'), 'overview');
  assert.equal(sidebarNav.canonicalSidebarPageKey('resources'), 'resources');
  assert.equal(sidebarNav.canonicalSidebarPageKey('machines'), 'resources');
  assert.equal(sidebarNav.canonicalSidebarPageKey('devices'), 'resources');
  assert.equal(sidebarNav.canonicalSidebarPageKey('token_usage'), 'resources');

  assert.equal(sidebarNav.harmonySpaceForPageKey('home'), 'persona');
  assert.equal(sidebarNav.harmonySpaceForPageKey('overview'), 'overview');
  assert.equal(sidebarNav.harmonySpaceForPageKey('todos'), 'todo');
  assert.equal(sidebarNav.harmonySpaceForPageKey('resources'), 'resources');
  assert.equal(sidebarNav.harmonySpaceForPageKey('machines'), 'resources');
  assert.equal(sidebarNav.harmonySpaceForPageKey('devices'), 'resources');
  assert.equal(sidebarNav.harmonySpaceForPageKey('token_usage'), 'resources');

  // Legacy token_usage in Hub order upgrades cleanly when reading pages
  const upgraded = sidebarNav.readSidebarPages({
    order: ['home', 'overview', 'token_usage', 'inbox'],
    shown: ['overview'],
    hidden: ['machines']
  });
  assert.deepEqual(upgraded.order, ['home', 'overview', 'resources', 'inbox']);
  assert.deepEqual(upgraded.hidden, ['machines']);

  // Hub order/hidden using Web/iOS `'machines'` aligns cleanly with Harmony `'resources'` without duplicates
  // and inserts unmentioned defaults (`todos`) immediately before the following default (`resources`).
  const arranged = sidebarNav.arrangeHarmonyNavigationPages(
    ['overview', 'inbox', 'todo', 'resources', 'settings'],
    { order: ['machines', 'overview', 'inbox'], shown: [], hidden: ['machines', 'settings'] },
    new Set()
  );
  assert.deepEqual(arranged.shownSpaces, ['todo', 'overview', 'inbox', 'settings']);
  assert.deepEqual(arranged.hiddenSpaces, ['resources']);

  // Alias deduplication when both legacy `'devices'` and `'resources'` exist
  const deduped = sidebarNav.arrangeHarmonyNavigationPages(
    ['overview', 'resources', 'devices', 'settings'],
    { order: ['machines', 'devices', 'overview'], shown: [], hidden: [] },
    new Set(['devices'])
  );
  assert.deepEqual(deduped.shownSpaces, ['overview', 'settings']);
  assert.deepEqual(deduped.hiddenSpaces, ['resources']);

  // Start page visibility checks resolve across aliases and respect demoMode override
  assert.equal(
    sidebarNav.isCanonicalPageHidden('resources', { order: [], shown: [], hidden: ['machines'] }, new Set(), false),
    true
  );
  assert.equal(
    sidebarNav.isCanonicalPageHidden('resources', { order: [], shown: [], hidden: ['machines'] }, new Set(), true),
    false
  );
});

test('OverviewCore: greeting, core-weighted computers summary, CPU sparkline, and exception ranking', () => {
  assert.equal(overviewCore.greetingPeriodForHour(7), 'morning');
  assert.equal(overviewCore.greetingPeriodForHour(12), 'afternoon');
  assert.equal(overviewCore.greetingPeriodForHour(17), 'afternoon');
  assert.equal(overviewCore.greetingPeriodForHour(18), 'evening');

  const parsedMachines = resourcesCore.parseMetricsMachines({
    cards: [
      { id: 'mac-a', name: 'Studio A', online: true, cpu: { percent: 25, cores: 16 }, memory: { used: 32, total: 64 }, usage: { today: 50000 } },
      { id: 'mac-b', name: 'Node B', online: true, cpu: { percent: 95, cores: 4 }, memory: { used: 14, total: 16 }, usage: { today: 20000 } },
      { id: 'mac-c', name: 'Node C', online: true, cpu: { percent: 80, cores: 4 }, memory: { used: 8, total: 32 }, usage: { today: 10000 } },
      { id: 'mac-d', name: 'Offline Box', online: false, cpu: { percent: 0, cores: 8 }, memory: { used: 0, total: 32 }, usage: { today: 0 } }
    ]
  });
  const trend = overviewCore.normalizeCpuTrendSamples({
    points: [
      { cpu: { percent: 20 } },
      { cpu_percent: 50 },
      { cpu: 120 }
    ]
  });
  assert.deepEqual(trend, [0.2, 0.5, 1]);

  const summary = overviewCore.buildOverviewComputersSummary(parsedMachines, trend);
  assert.equal(summary.fleet.totalCount, 4);
  assert.equal(summary.fleet.onlineCount, 3);
  assert.equal(summary.fleet.offlineCount, 1);
  assert.equal(summary.fleet.criticalCount, 1);
  assert.equal(summary.fleet.busyCount, 2);
  assert.equal(summary.fleet.anyCritical, true);
  // Core-weighted CPU: (25*16 + 95*4 + 80*4) / 24 = 1100 / 24 = 45.833...
  assert.ok(Math.abs(summary.fleet.cpuPercent - (1100 / 24)) < 0.01);
  // Memory bytes: (32 + 14 + 8) / (64 + 16 + 32) = 54 / 112 = 48.21%
  assert.ok(Math.abs(summary.fleet.memoryPercent - (5400 / 112)) < 0.01);
  // Exceptions sorted critical > warning > offline, preview capped at 2
  assert.deepEqual(summary.previewExceptions.map((e) => `${e.id}:${e.kind}`), ['mac-b:critical', 'mac-c:warning']);
  assert.deepEqual(summary.fleet.exceptions.map((e) => e.id), ['mac-b', 'mac-c', 'mac-d']);
});

test('OverviewCore & TokenUsage: pace-based Today tokens tile falls back cleanly without false comparisons', () => {
  // With pace from GET /api/v1/usage/hours?days=1
  const hoursWithPace = tokenUsage.parseUsageHoursResponse({
    stored: true,
    hours: [{ t: 1000, date: '2026-12-06', hour: 9, in: 100, out: 50 }],
    pace: {
      today: 120000,
      usual_by_now: 100000,
      usual_day: 240000,
      projected: 288000,
      days: 14,
      usual_hours: [10000, 15000]
    }
  });
  const fromPace = tokenUsage.evaluateResourcesTodaySummary(hoursWithPace, 999);
  assert.equal(fromPace.source, 'pace');
  assert.equal(fromPace.todayTokens, 120000);
  assert.equal(fromPace.aheadPercent, 20);

  // Without pace (older hub): sums latest day in hours, leaves aheadPercent = null (no misleading avg delta!)
  const hoursNoPace = tokenUsage.parseUsageHoursResponse({
    stored: true,
    hours: [
      { t: 100, date: '2026-12-05', hour: 23, in: 9000, out: 1000 },
      { t: 200, date: '2026-12-06', hour: 8, in: 3000, out: 1000 },
      { t: 300, date: '2026-12-06', hour: 9, in: 2000, out: 500 }
    ]
  });
  const fromHours = tokenUsage.evaluateResourcesTodaySummary(hoursNoPace, 999);
  assert.equal(fromHours.source, 'hours');
  assert.equal(fromHours.todayTokens, 6500);
  assert.equal(fromHours.aheadPercent, null);

  // Machine cards fallback when hours unavailable
  const fromMachines = tokenUsage.evaluateResourcesTodaySummary(null, 80000);
  assert.equal(fromMachines.source, 'machines');
  assert.equal(fromMachines.todayTokens, 80000);
  assert.equal(fromMachines.aheadPercent, null);

  // Today cumulative curve & normalized sparkline
  const curve = tokenUsage.buildResourcesTodayCurve(hoursWithPace);
  assert.ok(curve);
  assert.equal(curve.cumulative.length, 10);
  assert.equal(curve.cumulative[9], 150);
  assert.equal(curve.sparkline.length, 10);
  assert.ok(curve.sparkline[9] >= 0 && curve.sparkline[9] <= 1);
});

test('OverviewCore: KB stats, Needs You, read-only Today schedule timeline, and Digest/Attention fallbacks', () => {
  const kbStats = overviewCore.parseKBStatsResponse({
    entries: { docs: 12, meetings: 4, people: 4, total: 20 },
    disk: { bytes: 409600 },
    search_index: { ready: true, updated_at: '2026-12-06T08:00:00Z' }
  });
  assert.equal(kbStats.available, true);
  assert.equal(kbStats.total, 20);
  assert.equal(kbStats.indexReady, true);
  assert.equal(kbStats.segments.length, 3);

  const kbFallback = overviewCore.buildFallbackKnowledgeSummary({ docs: 5, people: 3 });
  assert.equal(kbFallback.available, true);
  assert.equal(kbFallback.fromStatsEndpoint, false);
  assert.equal(kbFallback.total, 8);
  assert.equal(overviewCore.isOverviewEndpointUnsupportedStatus(404), true);
  assert.equal(overviewCore.isOverviewEndpointUnsupportedStatus(405), true);
  assert.equal(overviewCore.isOverviewEndpointUnsupportedStatus(500), false);

  // Needs You excludes resolved & displayOnly interactions and non-waiting normal todos
  const needsYou = overviewCore.buildOverviewNeedsYouItems(
    [
      { id: 'i1', title: 'Approve bash', subtitle: 'Mac', kind: 'permission', status: 'pending', machineId: 'm1', sessionId: 's1', urgent: false, displayOnly: false, updatedAtMs: 10 },
      { id: 'i2', title: 'Mirror card', subtitle: '', kind: 'notice', status: 'pending', machineId: 'm1', sessionId: 's1', urgent: false, displayOnly: true, updatedAtMs: 20 },
      { id: 'i3', title: 'Old resolved', subtitle: '', kind: 'question', status: 'resolved', machineId: 'm1', sessionId: 's1', urgent: true, displayOnly: false, updatedAtMs: 30 }
    ],
    [
      { id: 't1', title: 'Review RFC', subtitle: '', status: 'waiting_user', needsYou: true, dueAtMs: null, allDay: false, updatedAtMs: 15, urgent: true },
      { id: 't2', title: 'Normal task', subtitle: '', status: 'open', needsYou: false, dueAtMs: null, allDay: false, updatedAtMs: 50, urgent: false }
    ]
  );
  assert.deepEqual(needsYou.map((x) => x.id), ['todo:t1', 'inter:i1']);

  // Schedule + Now divider ordering
  const now = new Date('2026-12-06T12:00:00Z').getTime();
  const cal = overviewCore.buildOverviewScheduleAndCalendar(
    [
      { id: 'm1', title: 'Morning Standup', location: 'VC', startMs: now - 2 * 3600_000, endMs: now - 3600_000, allDay: false },
      { id: 'm2', title: 'Afternoon Design', location: 'Room 2', startMs: now + 3600_000, endMs: now + 7200_000, allDay: false }
    ],
    [
      { id: 't3', title: 'Release check', subtitle: '', status: 'open', needsYou: false, dueAtMs: now + 5400_000, allDay: false, updatedAtMs: now, urgent: false }
    ],
    [
      { id: 'r1', title: 'Hourly sync', enabled: true, nextRunAtMs: now + 1800_000 },
      { id: 'r2', title: 'Disabled routine', enabled: false, nextRunAtMs: now + 600_000 }
    ],
    now
  );
  assert.equal(cal.clearSchedule, false);
  assert.equal(cal.nextEvent?.title, 'Afternoon Design');
  assert.equal(cal.nowDividerIndex, 1);
  assert.deepEqual(
    cal.timelineItems.map((i) => i.title),
    ['Morning Standup', 'Hourly sync', 'Afternoon Design', 'Release check']
  );

  // Optional Digest & Attention metrics parsers + 404/empty graceful null
  assert.equal(overviewCore.parseOverviewDigestResponse({}), null);
  assert.equal(overviewCore.parseAttentionMetricsResponse({}), null);

  const digest = overviewCore.parseOverviewDigestResponse({
    axis: 'category',
    total: 2,
    items: [{ id: 'd1', kind: 'decision', title: 'Pending approval', reason_chips: ['Needs you'], session_id: 's1', machine_id: 'm1' }],
    clusters: [{ key: 'eng', label: 'Engineering', count: 2 }]
  });
  assert.equal(digest.items.length, 1);
  assert.equal(digest.items[0].reasonChips[0], 'Needs you');

  const attention = overviewCore.parseAttentionMetricsResponse({
    '7d': { intercepted: 12, held: 3, silenced: 4, handled_todos: 8, pending_queue: 2 },
    '30d': { intercepted: 40, held: 10, silenced: 15, handled_todos: 31, pending_queue: 2 }
  });
  assert.equal(attention.days7.intercepted, 12);
  assert.equal(attention.days7.handledTodos, 8);

  // OverviewModel static safety: never invokes write verbs or POST .../today in executable code
  const overviewModelSrc = readEts('models/OverviewModel.ets')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/.*$/gm, '');
  assert.doesNotMatch(overviewModelSrc, /'POST'|'PUT'|'PATCH'|'DELETE'|\/today/);
});

test('ResourcesCore & TokenUsage: tightest quota calculation and By model parsing + stacking + older hub safety', () => {
  const now = Date.parse('2026-12-06T10:00:00Z');
  const accounts = resourcesCore.parseResourcesQuotaAccounts({
    accounts: [
      {
        id: 'acc-1',
        provider: 'anthropic',
        name: 'Claude Max',
        sampled_at: new Date(now - 60_000).toISOString(),
        windows: [
          { label: '5h', window_minutes: 300, used_percent: 88, resets_at: new Date(now + 45 * 60_000).toISOString(), protect_percent: 90 },
          { label: '7d', window_minutes: 10080, used_percent: 30, resets_at: new Date(now + 5 * 86400_000).toISOString() }
        ]
      },
      {
        id: 'acc-stale-old',
        provider: 'openai',
        name: 'Very Old',
        sampled_at: new Date(now - 5 * 86400_000).toISOString(),
        windows: [{ label: '5h', used_percent: 99 }]
      }
    ]
  });
  const tightest = resourcesCore.selectTightestQuotaSummary(accounts, now);
  assert.ok(tightest);
  assert.equal(tightest.accountId, 'acc-1');
  assert.equal(tightest.windowLabel, '5h');
  assert.equal(tightest.remainingPercent, 12);
  // Headroom = 90 - 88 = 2 < 5 -> danger tone
  assert.equal(tightest.tone, 'danger');
  assert.equal(tightest.resetKind, 'mins');
  assert.equal(tightest.resetPrimaryArg, 45);
  assert.equal(tightest.accountCount, 1);

  assert.equal(resourcesCore.parseResourcesSection('computers'), 'computers');
  assert.equal(resourcesCore.parseResourcesSection('machines'), 'computers');
  assert.equal(resourcesCore.parseResourcesSection('quotas'), 'quotas');
  assert.equal(resourcesCore.parseResourcesSection('unknown'), 'usage');

  // By model parsing & older-hub backward compatibility
  const olderHubProjects = tokenUsage.parseUsageProjectsResponse({
    zone: 'UTC',
    stored: true,
    ranges: [{ days: 7, total: { in: 1000, out: 500 }, projects: [], not_split: {} }]
  });
  assert.equal(tokenUsage.hasUsageModels(olderHubProjects), false);

  const modernProjects = tokenUsage.parseUsageProjectsResponse({
    zone: 'UTC',
    stored: true,
    ranges: [
      {
        days: 7,
        total: { in: 500, cache_write: 100, cache_read: 300, out: 100, req: 10 },
        projects: [],
        not_split: {},
        models: [
          { key: 'anthropic/claude-sonnet-4-6-20260101', slot: 1, share: 0.5, tokens: { in: 250, out: 250, req: 5 } },
          { key: 'openai/gpt-5-codex', slot: 2, share: 0.3, tokens: { in: 200, out: 100, req: 3 } },
          { key: 'deepseek-r1', slot: 0, share: 0.12, tokens: { in: 100, out: 20, req: 1 } },
          { key: '', slot: 0, share: 0.08, tokens: { in: 60, out: 20, req: 1 } }
        ]
      }
    ],
    model_days: [
      { date: '2026-12-01', slots: [10, 50, 30, 0, 0, 0] },
      { date: '2026-12-06', slots: [20, 80, 40, 0, 0, 0] }
    ],
    model_hours: [
      { t: 100, hour: 9, slots: [5, 25, 15, 0, 0, 0] }
    ]
  });
  assert.equal(tokenUsage.hasUsageModels(modernProjects), true);
  assert.equal(tokenUsage.formatModelDisplayName('anthropic/claude-sonnet-4-6-20260101'), 'claude-sonnet-4-6');

  const modelSplit = tokenUsage.summarizeUsageModels(modernProjects, '7d');
  assert.ok(modelSplit);
  assert.equal(modelSplit.slotted.length, 2);
  assert.equal(modelSplit.slotted[0].displayName, 'claude-sonnet-4-6');
  assert.equal(modelSplit.otherModels.length, 1);
  assert.equal(modelSplit.otherTokens.total, 120);
  assert.equal(modelSplit.unknownModel?.model.key, '');
  assert.equal(modelSplit.unknownModel?.model.tokens.total, 80);

  const dayChart = tokenUsage.buildModelStackedColumns(modernProjects, '7d');
  assert.equal(dayChart.columns.length, 2);
  assert.equal(dayChart.columns[1].total, 140);
  // Stack segments retain [slot 1, slot 2, ..., slot 0 (Other)] order
  assert.deepEqual(dayChart.columns[1].segments.map((s) => s.slot), [1, 2, 0]);

  const hourChart = tokenUsage.buildModelStackedColumns(modernProjects, 'today');
  assert.equal(hourChart.columns.length, 1);
  assert.equal(hourChart.columns[0].label, '09');
});

test('Demo Mode snapshots hydrate complete Overview & Resources data offline', () => {
  const demoRes = resourcesCore.createDemoResourcesSnapshot(Date.parse('2026-12-06T14:00:00Z'));
  assert.equal(demoRes.daysData.days.length, 140);
  assert.equal(tokenUsage.hasUsageModels(demoRes.projectsData), true);
  assert.ok(demoRes.todaySummary.todayTokens > 0);
  assert.ok(demoRes.todayCurve && demoRes.todayCurve.sparkline.length > 0);
  assert.equal(demoRes.fleetSummary.onlineCount, 2);
  assert.ok(demoRes.tightestQuota);

  const demoOverview = overviewCore.createDemoOverviewSnapshot(Date.parse('2026-12-06T10:00:00Z'));
  assert.equal(demoOverview.computers.fleet.onlineCount, 2);
  assert.ok(demoOverview.computers.cpuTrend.length > 0);
  assert.ok(demoOverview.knowledge.total > 0);
  assert.equal(demoOverview.calendar.clearSchedule, false);
  assert.ok(demoOverview.needsYou.length > 0);
  assert.ok(demoOverview.digest.items.length > 0);
  assert.ok(demoOverview.attention.days7.intercepted > 0);
});

test('4-Locale Strings parity, zero cross-file duplicates, and Harmony UI design invariants', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const tables = {};
  for (const locale of locales) {
    const data = readJson(`${locale}/element/overview_resources.json`);
    assert.ok(Array.isArray(data.string) && data.string.length > 0);
    const map = new Map();
    for (const entry of data.string) {
      assert.ok(entry.name && typeof entry.value === 'string');
      assert.equal(map.has(entry.name), false, `duplicate key in ${locale}/overview_resources.json: ${entry.name}`);
      map.set(entry.name, entry.value);
    }
    tables[locale] = map;

    // Check zero key collisions against ALL sibling JSON files in same locale
    const elementDir = new URL(`${locale}/element/`, RES_ROOT);
    const otherStrings = new Set();
    for (const fileName of readdirSync(elementDir)) {
      if (!fileName.endsWith('.json') || fileName === 'overview_resources.json' || fileName === 'color.json') continue;
      const other = JSON.parse(readFileSync(new URL(fileName, elementDir), 'utf8'));
      for (const s of other.string || []) {
        otherStrings.add(s.name);
      }
    }
    for (const k of map.keys()) {
      assert.equal(otherStrings.has(k), false, `cross-file duplicate string key ${k} in ${locale}`);
    }
  }

  const baseKeys = Array.from(tables.base.keys()).sort();
  for (const locale of locales.slice(1)) {
    const keys = Array.from(tables[locale].keys()).sort();
    assert.deepEqual(keys, baseKeys, `key parity mismatch in ${locale}`);
    for (const k of baseKeys) {
      assert.deepEqual(
        extractPlaceholders(tables[locale].get(k)),
        extractPlaceholders(tables.base.get(k)),
        `placeholder mismatch for ${k} in ${locale}`
      );
    }
  }

  // Exact localized terminology parity with iOS / Web (#262ed9f0fd)
  assert.equal(tables.zh_CN.get('overview'), '总览');
  assert.equal(tables.zh_CN.get('resources'), '资源');
  assert.equal(tables.ja_JP.get('overview'), '概要');
  assert.equal(tables.ja_JP.get('resources'), 'リソース');

  // Design hygiene checks across new/edited components
  for (const rel of ['components/OverviewPage.ets', 'components/ResourcesPage.ets', 'components/TokenUsageSheet.ets']) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /#[0-9a-fA-F]{6,8}\b/, `forbidden hardcoded hex literal in ${rel}`);
    assert.doesNotMatch(src, /\.bindMenu\s*\(\s*\(\s*\)\s*=>/, `forbidden arrow .bindMenu in ${rel}`);
    assert.match(src, /minFontScale\(/, `missing minFontScale in ${rel}`);
    assert.match(src, /maxFontScale\(/, `missing maxFontScale in ${rel}`);
  }

  const usageSrc = readEts('components/TokenUsageSheet.ets');
  assert.match(usageSrc, /\.id\(this\.embedded \? 'token\.usage\.embedded' : 'token\.usage\.sheet'\)/);
  assert.match(usageSrc, /closeIdentity:\s*'token\.usage\.close'/);
  assert.match(usageSrc, /token\.usage\.summary/);
});
