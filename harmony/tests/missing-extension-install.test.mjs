import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  findOfficialMarketInstallEntry,
  hasExtensionManagerFeature,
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

test('SettingsPage and KnowledgeWorkspacePage wire missing-extension install CTAs', () => {
  const settings = readFileSync(new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url), 'utf8');
  assert.match(settings, /openCatalogForExtension/);
  assert.match(settings, /connector\.missing\.install/);
  assert.match(settings, /findOfficialMarketInstallEntry/);

  const kb = readFileSync(new URL('../entry/src/main/ets/components/KnowledgeWorkspacePage.ets', import.meta.url), 'utf8');
  assert.match(kb, /recordings\.module\.off\.install/);
  assert.match(kb, /onOpenExtensionMarket/);
});
