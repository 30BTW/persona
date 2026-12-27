import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  finalizeConnectorDetailLoad,
  findOfficialMarketInstallEntry,
  hasExtensionManagerFeature,
  resolveConnectorDetailOutcome,
  resolveModuleOffConnectorPresentation,
} from '../entry/src/main/ets/core/HubModules.ts';

test('hasExtensionManagerFeature detects extension_manager or legacy plugin_manager', () => {
  assert.equal(hasExtensionManagerFeature(['modules', 'extension_manager']), true);
  assert.equal(hasExtensionManagerFeature(['modules', 'plugin_manager']), true);
  assert.equal(hasExtensionManagerFeature(['modules']), false);
  assert.equal(hasExtensionManagerFeature([]), false);
});

test('findOfficialMarketInstallEntry prefers signed official market and rejects installed, problematic, broken, or unofficial entries', () => {
  const markets = [
    { id: 'official-legacy', official: true },
    { id: 'official', official: true, signature: { state: 'signed' } },
    { id: 'official-broken', official: true, error: 'rate limited' },
    { id: 'community', official: false },
  ];
  const extensions = [
    { market: 'official-legacy', id: 'mail', name: 'Mail', version: '1.0.0' },
    { market: 'official', id: 'mail', name: 'Mail', version: '1.0.0' },
    { market: 'official', id: 'github', name: 'GitHub', version: '0.8.0' },
    { market: 'official', id: 'recording', name: 'Recording', version: '1.2.0', installed: '1.2.0' },
    { market: 'official', id: 'briefing', name: 'Briefing', version: '1.0.0', problem: 'needs newer hub' },
    { market: 'official-broken', id: 'second-opinion', name: 'Second Opinion', version: '1.0.0' },
    { market: 'community', id: 'web-publishing', name: 'Web Publishing', version: '1.0.0' },
  ];

  assert.deepEqual(findOfficialMarketInstallEntry(markets, extensions, 'mail'), {
    market: 'official',
    id: 'mail',
  });
  assert.deepEqual(findOfficialMarketInstallEntry(markets, extensions, 'github'), {
    market: 'official',
    id: 'github',
  });
  assert.equal(findOfficialMarketInstallEntry(markets, extensions, 'recording'), null);
  assert.equal(findOfficialMarketInstallEntry(markets, extensions, 'briefing'), null);
  assert.equal(findOfficialMarketInstallEntry(markets, extensions, 'second-opinion'), null);
  assert.equal(findOfficialMarketInstallEntry(markets, extensions, 'web-publishing'), null);
});

test('findOfficialMarketInstallEntry falls back to unsigned error-free official market when no signed market exists', () => {
  const markets = [{ id: 'official-legacy', official: true }];
  const extensions = [{ market: 'official-legacy', id: 'mail', name: 'Mail', version: '1.0.0' }];
  assert.deepEqual(findOfficialMarketInstallEntry(markets, extensions, 'mail'), {
    market: 'official-legacy',
    id: 'mail',
  });
});

test('resolveConnectorDetailOutcome distinguishes module_off, load_error, and truly not_installed', () => {
  // Module disabled -> keep read-only notice, never treat as missing extension.
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: false, loading: false, error: '', loaded: false, found: false }),
    'module_off',
  );
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: false, loading: false, error: 'failed', loaded: true, found: false }),
    'module_off',
  );
  // Connector list load failed -> keep original error, never treat as missing extension.
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: true, loading: false, error: 'failed', loaded: false, found: false }),
    'load_error',
  );
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: true, loading: false, error: 'offline', loaded: true, found: false }),
    'load_error',
  );
  // Still loading or list not yet read -> stay ready (do not flash missing state).
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: true, loading: true, error: '', loaded: false, found: false }),
    'ready',
  );
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: true, loading: false, error: '', loaded: false, found: false }),
    'ready',
  );
  // List succeeded and connector is present -> ready.
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: true, loading: false, error: '', loaded: true, found: true }),
    'ready',
  );
  // List succeeded with no error and connector is genuinely absent -> not_installed.
  assert.equal(
    resolveConnectorDetailOutcome({ allowed: true, loading: false, error: '', loaded: true, found: false }),
    'not_installed',
  );
});

test('finalizeConnectorDetailLoad preserves list-read error after openConnector clears error and skips ready follow-ups', () => {
  // Mirrors ManagementModel.load('connectors') failing with error='failed' followed by openConnector(row) clearing error=''.
  const management = { error: 'failed', loading: false, selectedId: '', rows: [] };
  const openConnector = () => {
    management.selectedId = 'mail';
    management.error = '';
  };
  let fetchedMailSettings = false;
  let openedCatalog = false;

  const failed = finalizeConnectorDetailLoad(
    management.error,
    openConnector,
    (err) => { management.error = err; },
    true,
    management.loading,
    () => false,
  );
  if (failed.outcome === 'not_installed') openedCatalog = true;
  if (failed.outcome === 'ready') fetchedMailSettings = true;

  assert.equal(failed.loaded, false);
  assert.equal(failed.restoredError, 'failed');
  assert.equal(management.error, 'failed');
  assert.equal(management.selectedId, 'mail');
  assert.equal(failed.outcome, 'load_error');
  assert.equal(openedCatalog, false);
  assert.equal(fetchedMailSettings, false);

  // When list read succeeded with no matching connector, outcome is not_installed and error remains empty.
  management.error = '';
  const missing = finalizeConnectorDetailLoad(
    management.error,
    openConnector,
    (err) => { management.error = err; },
    true,
    management.loading,
    () => false,
  );
  assert.equal(missing.loaded, true);
  assert.equal(management.error, '');
  assert.equal(missing.outcome, 'not_installed');

  // When list read succeeded and connector is present, outcome is ready.
  management.error = '';
  const present = finalizeConnectorDetailLoad(
    management.error,
    openConnector,
    (err) => { management.error = err; },
    true,
    management.loading,
    () => true,
  );
  assert.equal(present.loaded, true);
  assert.equal(management.error, '');
  assert.equal(present.outcome, 'ready');
});

test('resolveModuleOffConnectorPresentation keeps read-only notice and shows install catalog only on clean official match without auto-preview', () => {
  const withMarket = ['modules', 'extension_manager'];
  const withoutMarket = ['modules'];
  const markets = [
    { id: 'official', official: true, signature: { state: 'signed' } },
    { id: 'community', official: false },
  ];
  const extensions = [
    { market: 'official', id: 'mail', name: 'Mail', version: '1.0.0' },
    { market: 'official', id: 'larksync', name: 'Feishu', version: '1.0.0' },
    { market: 'official', id: 'already-installed', name: 'Installed', version: '1.0.0', installed: '1.0.0' },
    { market: 'community', id: 'community-only', name: 'Community', version: '1.0.0' },
  ];

  // Disabled module + hub has market + clean catalog load + official uninstalled match:
  // keep read_only notice at top AND show install catalog below, without auto-opening preview.
  const matchedMail = resolveModuleOffConnectorPresentation({
    features: withMarket,
    catalogLoaded: true,
    markets,
    extensions,
    extensionId: 'mail',
  });
  assert.deepEqual(matchedMail, {
    presentation: 'notice_with_install',
    showNotice: true,
    showInstallCatalog: true,
    autoPreview: false,
    match: { market: 'official', id: 'mail' },
  });

  const matchedFeishu = resolveModuleOffConnectorPresentation({
    features: withMarket,
    catalogLoaded: true,
    markets,
    extensions,
    extensionId: 'larksync',
  });
  assert.deepEqual(matchedFeishu, {
    presentation: 'notice_with_install',
    showNotice: true,
    showInstallCatalog: true,
    autoPreview: false,
    match: { market: 'official', id: 'larksync' },
  });

  // Catalog load failed -> notice only, no install catalog, no auto-preview.
  assert.deepEqual(
    resolveModuleOffConnectorPresentation({
      features: withMarket,
      catalogLoaded: false,
      markets,
      extensions,
      extensionId: 'mail',
    }),
    {
      presentation: 'notice_only',
      showNotice: true,
      showInstallCatalog: false,
      autoPreview: false,
      match: null,
    },
  );

  // Catalog loaded cleanly but no official uninstalled match (absent, already installed, or unofficial) -> notice only.
  for (const id of ['unknown-connector', 'already-installed', 'community-only']) {
    assert.deepEqual(
      resolveModuleOffConnectorPresentation({
        features: withMarket,
        catalogLoaded: true,
        markets,
        extensions,
        extensionId: id,
      }),
      {
        presentation: 'notice_only',
        showNotice: true,
        showInstallCatalog: false,
        autoPreview: false,
        match: null,
      },
    );
  }

  // Hub without extension market -> notice only, no install catalog, no auto-preview.
  assert.deepEqual(
    resolveModuleOffConnectorPresentation({
      features: withoutMarket,
      catalogLoaded: true,
      markets,
      extensions,
      extensionId: 'mail',
    }),
    {
      presentation: 'notice_only',
      showNotice: true,
      showInstallCatalog: false,
      autoPreview: false,
      match: null,
    },
  );
});

test('SettingsPage and KnowledgeWorkspacePage wire missing-extension install flows', () => {
  const settings = readFileSync(new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url), 'utf8');
  assert.match(settings, /openMissingConnectorCatalogInPlace/);
  assert.match(settings, /loadModuleOffConnectorPage/);
  assert.match(settings, /missingConnectorCatalogFor/);
  assert.match(settings, /missingConnectorReadOnlyNotice/);
  assert.match(settings, /connectorsListLoaded/);
  assert.match(settings, /finalizeConnectorDetailLoad/);
  assert.match(settings, /resolveConnectorDetailOutcome/);
  assert.match(settings, /resolveModuleOffConnectorPresentation/);
  assert.match(settings, /tr\('read_only'\)/);
  assert.match(settings, /findOfficialMarketInstallEntry/);
  // Ensure loadModuleOffConnectorPage never auto-opens permission preview.
  const moduleOffBody = settings.slice(
    settings.indexOf('private async loadModuleOffConnectorPage('),
    settings.indexOf('private async openCatalog('),
  );
  assert.ok(moduleOffBody.length > 0);
  assert.doesNotMatch(moduleOffBody, /previewCatalogRow|loadCatalogAndAutoPreview/);

  const kb = readFileSync(new URL('../entry/src/main/ets/components/KnowledgeWorkspacePage.ets', import.meta.url), 'utf8');
  assert.match(kb, /recordings\.module\.off\.install/);
  assert.match(kb, /onOpenExtensionMarket/);
});
