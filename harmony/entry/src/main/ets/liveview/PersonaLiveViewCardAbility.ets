import type { common } from '@kit.AbilityKit';
import { LiveViewCardExtensionAbility } from '@kit.LiveViewKit';
import type { CardInfo } from '@kit.LiveViewKit';
import { sanitizeFleetInteractionId, sanitizeFleetTimestamp } from '../core/FleetLiveState';
import { projectLiveCardParams } from '../core/LockScreenLiveFormState';
import { Strings } from '../design/Strings';

/**
 * HarmonyOS 7 (API 26) LiveView custom expansion card extension ability (`LAYOUT_TYPE_CUSTOM = 100`).
 * Projects fleet multi-agent status and live recording state into `pages/LiveViewCardPage`
 * while binding extension resources so localized badges and defaults render cleanly.
 */
export default class PersonaLiveViewCardAbility extends LiveViewCardExtensionAbility {
  public onRender(param: Record<string, string>): CardInfo {
    try {
      const ctx = this.context as Object as common.Context | undefined;
      if (ctx?.resourceManager) {
        Strings.bind(ctx.resourceManager);
      }
    } catch (_) {}
    const safe = projectLiveCardParams(param || {});
    const rawFontColor = param && typeof param['ohos.extra.param.key.fontColor'] === 'string'
      ? param['ohos.extra.param.key.fontColor'].trim()
      : '';
    const safeFontColor = /^#[0-9A-Fa-f]{6,8}$/.test(rawFontColor) ? rawFontColor : '';
    const storage = new LocalStorage();
    storage.setOrCreate('mode', safe['mode'] || 'fleet');
    storage.setOrCreate('phase', safe['phase'] || 'working');
    storage.setOrCreate('title', safe['title'] || '');
    storage.setOrCreate('subtitle', safe['subtitle'] || '');
    storage.setOrCreate('needsYou', safe['needsYou'] || '0');
    storage.setOrCreate('working', safe['working'] || '0');
    storage.setOrCreate('unread', safe['unread'] || '0');
    const safeInteraction0 = sanitizeFleetInteractionId(safe['itemInteraction0'] || '');
    const safeInteraction1 = sanitizeFleetInteractionId(safe['itemInteraction1'] || '');
    const safeCreatedAt0 = safeInteraction0 ? sanitizeFleetTimestamp(safe['itemCreatedAt0'] || '') : '';
    const safeCreatedAt1 = safeInteraction1 ? sanitizeFleetTimestamp(safe['itemCreatedAt1'] || '') : '';
    storage.setOrCreate('item0', safe['item0'] || '');
    storage.setOrCreate('item1', safe['item1'] || '');
    storage.setOrCreate('itemKind0', safe['itemKind0'] || '');
    storage.setOrCreate('itemKind1', safe['itemKind1'] || '');
    storage.setOrCreate('itemAction0', safeInteraction0 ? (safe['itemAction0'] || '') : '');
    storage.setOrCreate('itemAction1', safeInteraction1 ? (safe['itemAction1'] || '') : '');
    storage.setOrCreate('itemAllowBlocked0', safe['itemAllowBlocked0'] || '');
    storage.setOrCreate('itemAllowBlocked1', safe['itemAllowBlocked1'] || '');
    storage.setOrCreate('itemInteraction0', safeInteraction0);
    storage.setOrCreate('itemInteraction1', safeInteraction1);
    storage.setOrCreate('itemCreatedAt0', safeCreatedAt0);
    storage.setOrCreate('itemCreatedAt1', safeCreatedAt1);
    storage.setOrCreate('topic', safe['topic'] || '');
    storage.setOrCreate('status', safe['status'] || '');
    storage.setOrCreate('total', safe['total'] || '0');
    storage.setOrCreate('progress', safe['progress'] || '0');
    storage.setOrCreate('autoJoin', safe['autoJoin'] || '0');
    storage.setOrCreate('targetEpochMs', safe['targetEpochMs'] || '0');
    storage.setOrCreate('startedAtEpochMs', safe['startedAtEpochMs'] || '0');
    storage.setOrCreate('fontColor', safeFontColor);
    const cardInfo: CardInfo = {
      pagePath: 'pages/LiveViewCardPage',
      storage: storage
    };
    return cardInfo;
  }
}
