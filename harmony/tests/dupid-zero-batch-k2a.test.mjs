import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

test('PR-K2a/K2b disambiguated literal component IDs are unique across harmony/entry/src/main/ets with zero remaining duplicates', () => {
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
    'chat.more.fallback': ['components/Conversation.ets'],
    'inbox.reply': ['components/InboxWorkspacePage.ets'],
    'inbox.reply.generic': ['components/InboxWorkspacePage.ets'],
    'integrations.v2.detail.open_settings': ['components/IntegrationsV2Page.ets'],
    'integrations.v2.legacy.detail.open_settings': ['components/IntegrationsV2Page.ets'],
    'machines.screen': ['components/MachineDirectory.ets'],
    'session.files.more': ['components/SessionTools.ets'],
    'session.files.path': ['components/SessionTools.ets'],
    'session.files.path.breadcrumbs': ['components/SessionTools.ets'],
    'settings.machines.screen': ['components/settings/MachineScreenActionRow.ets']
  };

  for (const [id, expectedFiles] of Object.entries(expectedSingleOwners)) {
    assert.deepEqual(
      owners[id] || [],
      expectedFiles,
      `expected exactly one literal .id('${id}') in ${expectedFiles.join(', ')}, got ${JSON.stringify(owners[id])}`
    );
  }

  // Zero remaining duplicate literal ArkUI component IDs across harmony/entry/src/main/ets.
  const pendingFollowUpAllowed = new Set([]);
  const unexpectedDuplicates = Object.entries(owners)
    .filter(([id, locs]) => locs.length > 1 && !pendingFollowUpAllowed.has(id));

  assert.deepEqual(
    unexpectedDuplicates,
    [],
    `unexpected literal duplicate .id() entries found: ${JSON.stringify(unexpectedDuplicates)}`
  );
});

test('PR-K2b-1 Settings -> Machines Open Screen delegates to components/settings/MachineScreenActionRow with unique settings.machines.screen ID and preserved guard', () => {
  const rowSrc = readFileSync(
    new URL('../entry/src/main/ets/components/settings/MachineScreenActionRow.ets', import.meta.url),
    'utf8'
  );
  const settingsSrc = readFileSync(
    new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url),
    'utf8'
  );

  assert.match(rowSrc, /@ComponentV2\s+export struct MachineScreenActionRow/);
  assert.match(
    rowSrc,
    /Button\(tr\('computer_screen_open'\)\)[\s\S]*?\.attributeModifier\(ButtonStyles\.secondary\)[\s\S]*?\.width\('100%'\)[\s\S]*?\.onClick\(\(\)\s*=>\s*this\.onOpenScreen\(\)\)[\s\S]*?\.id\('settings\.machines\.screen'\)/
  );
  assert.doesNotMatch(rowSrc, /\b(Index|ShellRoutes|Conversation|SettingsPage|SettingsV2View|SettingsDirectory)\b/);

  assert.match(settingsSrc, /import\s*\{\s*MachineScreenActionRow\s*\}\s*from\s*'\.\/settings\/MachineScreenActionRow'/);
  assert.doesNotMatch(settingsSrc, /\.id\('machines\.screen'\)/);
  assert.match(
    settingsSrc,
    /if\s*\(this\.canOpenScreen\(\)\)\s*ListItem\(\)\s*\{\s*MachineScreenActionRow\(\{\s*onOpenScreen:\s*\(\)\s*=>\s*\{\s*const row = this\.screenMachine\(\);\s*if\s*\(row && this\.canOpenScreen\(\)\)\s*this\.onComputer\(row\);\s*\}\s*\}\)\s*\}/
  );

  // Exercise the compiled struct param contract (default no-op + custom callback)
  const structStart = rowSrc.indexOf('export struct MachineScreenActionRow {');
  const buildStart = rowSrc.indexOf('  build()', structStart);
  assert.ok(structStart >= 0 && buildStart > structStart);
  const propBody = rowSrc
    .slice(rowSrc.indexOf('{', structStart) + 1, buildStart)
    .replace(/@Param\s+/g, '');
  const RowClass = new Function(
    stripTypeScriptTypes(`class MachineScreenActionRow {\n${propBody}\n}`, { mode: 'transform' }) + '\nreturn MachineScreenActionRow;'
  )();
  const defaultRow = new RowClass();
  assert.doesNotThrow(() => defaultRow.onOpenScreen());
  let calls = 0;
  defaultRow.onOpenScreen = () => { calls++; };
  defaultRow.onOpenScreen();
  assert.equal(calls, 1);
});

test('PR-K2b-2 SessionTools consolidates session.files.more into @Builder private fileMoreButton called from compact and wide branches', () => {
  const sessionToolsSrc = readFileSync(
    new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url),
    'utf8'
  );

  const idMatches = sessionToolsSrc.match(/\.id\('session\.files\.more'\)/g) || [];
  assert.equal(idMatches.length, 1, `expected exactly one .id('session.files.more'), got ${idMatches.length}`);

  const helperMatch = sessionToolsSrc.match(
    /@Builder\s+private\s+fileMoreButton\(compact:\s*boolean\)\s*\{([\s\S]*?)\n\s*\}\n\s*@Builder\s+folderBar\(\)/
  );
  assert.ok(helperMatch, 'expected @Builder private fileMoreButton(compact: boolean) directly above folderBar()');
  const helperBody = helperMatch[1];
  assert.match(helperBody, /\.width\(compact \? 36 : 44\)\.height\(compact \? 36 : 44\)/);
  assert.match(helperBody, /\.responseRegion\(ButtonStyles\.touchRegion\(compact \? 36 : 44\)\)/);
  assert.match(helperBody, /\.border\(compact \? \{width:0\.5,color:this\.cardRim\(\),radius:Tokens\.radiusCapsule\} : \{width:0\}\)/);
  assert.match(helperBody, /\.bindMenu\(this\.fileMenu\)\.accessibilityText\(tr\('more'\)\)\.id\('session\.files\.more'\)/);
  assert.match(helperBody, /\.bindSheet\(\$\$this\.transferOpen,this\.fileTransferForm\(\),\{title:\{title:tr\('file_transfer_title'\)\},height:SheetSize\.LARGE,showClose:true\}\)/);

  const folderBarStart = sessionToolsSrc.indexOf('@Builder folderBar()');
  const folderBarEnd = sessionToolsSrc.indexOf('private startFileDrag(', folderBarStart);
  assert.ok(folderBarStart >= 0 && folderBarEnd > folderBarStart);
  const folderBarBody = sessionToolsSrc.slice(folderBarStart, folderBarEnd);
  assert.match(folderBarBody, /if\s*\(this\.isCompactPane\)\s*\{[\s\S]*?this\.fileMoreButton\(true\)/);
  assert.match(folderBarBody, /if\s*\(!this\.isCompactPane\)\s*\{\s*this\.fileMoreButton\(false\)\s*\}/);
});
