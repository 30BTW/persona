import { pasteboard } from '@kit.BasicServicesKit';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Wire } from '../models/Wire';

function copyValue(value: string): void {
  try {
    pasteboard.getSystemPasteboard().setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, value))
      .then(() => toastCenter.success(tr('copied'))).catch(() => toastCenter.error(tr('failed')));
  } catch (_) { toastCenter.error(tr('failed')); }
}

function quotedWord(value: string): string {
  return "'" + value.replace(/'/g, "'\\''") + "'";
}

function canCompact(owner: ClientModel): boolean {
  return owner.connected && !owner.demo && owner.viewerRole === 'full' && owner.canSend() &&
    owner.features.includes('assistant_compact') && !owner.hasCompactionInFlight();
}

async function compact(owner: ClientModel, valid: () => boolean): Promise<void> {
  const row = owner.selected, id = row.session || row.id;
  const current = (): boolean => valid() && owner.selected.kind === 'conversation' && canCompact(owner);
  if (!id || !current()) return;
  try {
    await owner.repo().call('/api/v1/assistant/conversations/' + encodeURIComponent(id) + '/compact',
      'POST', Wire.payload(['machine_id'], [row.machine]), '', current);
    if (valid()) toastCenter.info(tr('sharing_compact_requested'));
  } catch (_) {
    if (valid()) toastCenter.error(tr('failed'));
  }
}

export function conversationDeveloperMenu(ui: UIContext, owner: ClientModel, valid: () => boolean): void {
  if (!valid() || owner.selected.kind !== 'conversation' || owner.viewerRole !== 'full' || owner.demo) return;
  const row = owner.selected, data = row.readData(), id = row.session || row.id;
  const current = (): boolean => valid() && owner.viewerRole === 'full' && !owner.demo;
  const folder = Wire.text(data, 'cwd') || row.path;
  const info = [row.title, row.machine, folder, id].filter((part: string) => !!part).join('\n');
  const items: SheetInfo[] = [];
  items.push({ title: tr('phone_session_info'), action: () => {
    if (current()) ui.showAlertDialog({ title: tr('phone_session_info'), message: info,
      confirm: { value: tr('done'), action: () => {} } });
  } });
  if (canCompact(owner)) items.push({ title: tr('sharing_compact'), action: () => { void compact(owner, current); } });
  const offer = (label: string, value: string): void => {
    if (value) items.push({ title: tr(label), action: () => { if (current()) copyValue(value); } });
  };
  offer('sharing_copy_folder', folder);
  offer('sharing_copy_info', info);
  offer('sharing_copy_id', id);
  const agent = Wire.text(data, 'agent'), source = Wire.text(data, 'source_kind');
  const thread = Wire.text(data, 'source_thread_id') || id;
  if (source !== 'runtime' && Wire.bool(Wire.object(data, 'capabilities'), 'terminal') &&
    /^[A-Za-z0-9_][A-Za-z0-9._:-]*$/.test(thread)) {
    const prefix = agent === 'codex' || source === 'codex_app_server' || source === 'codex_history' ? 'codex resume ' :
      agent === 'traex' ? 'traex resume ' : agent === 'claude' ? 'claude --resume ' : '';
    const path = folder.startsWith('~/') ? '~/' + quotedWord(folder.slice(2)) : quotedWord(folder);
    if (prefix) offer('sharing_copy_resume', (folder ? 'cd -- ' + path + ' && ' : '') + prefix + thread);
  }
  ui.showActionSheet({ title: tr('sharing_developer'), message: row.title, sheets: items });
}
