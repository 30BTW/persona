import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import test from 'node:test';

test('PR-K2a disambiguated literal component IDs are unique across harmony/entry/src/main/ets and no new duplicates exist', () => {
  const owners = JSON.parse(execFileSync('python3', ['-IB', '-c', `
import json, sys
sys.path.insert(0, '.')
from shell_boundaries import ROOT, ETS, native, runtime_inventory
root = ROOT / ETS
owners = {}
for path in sorted(root.rglob('*')):
    if path.suffix in ('.ets', '.ts'):
        rel = path.relative_to(root).as_posix()
        src = native.Source(path.read_text(encoding='utf-8'), path.suffix.lstrip('.'))
        ids, _ = runtime_inventory(src)
        for label in ids.elements():
            owners.setdefault(label, []).append(rel)
print(json.dumps({k: v for k, v in sorted(owners.items())}))
`], { cwd: new URL('../scripts/', import.meta.url), encoding: 'utf8' }));

  const expectedSingleOwners = {
    'inbox.reply': ['components/InboxWorkspacePage.ets'],
    'inbox.reply.generic': ['components/InboxWorkspacePage.ets'],
    'integrations.v2.detail.open_settings': ['components/IntegrationsV2Page.ets'],
    'integrations.v2.legacy.detail.open_settings': ['components/IntegrationsV2Page.ets'],
    'session.files.path': ['components/SessionTools.ets'],
    'session.files.path.breadcrumbs': ['components/SessionTools.ets']
  };

  for (const [id, expectedFiles] of Object.entries(expectedSingleOwners)) {
    assert.deepEqual(
      owners[id] || [],
      expectedFiles,
      `expected exactly one literal .id('${id}') in ${expectedFiles.join(', ')}, got ${JSON.stringify(owners[id])}`
    );
  }

  // Remaining literal duplicate IDs tracked for follow-up PRs:
  // - agents.worktree_cleanup.confirm (PR-P2B-1, AgentListPage.ets)
  // - chat.more.fallback (PR-G2a, Conversation.ets)
  // - machines.screen (blocked on SettingsPage.ets #47998 + Core UI Governance native_host_guard)
  // - session.files.more (blocked on Core UI Governance native_host_guard complementary branch guards)
  const pendingFollowUpAllowed = new Set([
    'agents.worktree_cleanup.confirm',
    'chat.more.fallback',
    'machines.screen',
    'session.files.more'
  ]);
  const unexpectedDuplicates = Object.entries(owners)
    .filter(([id, locs]) => locs.length > 1 && !pendingFollowUpAllowed.has(id));

  assert.deepEqual(
    unexpectedDuplicates,
    [],
    `unexpected literal duplicate .id() entries found: ${JSON.stringify(unexpectedDuplicates)}`
  );
});
