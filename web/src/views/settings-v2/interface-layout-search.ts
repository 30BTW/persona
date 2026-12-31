// Shared Interface Layout Workbench search aliases, URL-safe anchor codec, and granular Settings v2 search index.
// Consumed by both WorkbenchSearch (inside InterfaceLayoutPage) and Settings v2 / Cmd+K search (registry.ts).
import { moduleOnRuntimeId } from "../../core/module-host";
import { t } from "../../i18n";
import { publicPlacementsSnapshot } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { scoreSettingsMatch } from "../settings/search";
import { getWorkbenchItem, WORKBENCH_REGIONS } from "./interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "./interface-layout-model";
import { isWorkbenchEntryAvailable, type EntryAvailabilityPredicate } from "./layout-workbench/module-gating";

const COMPOSER_ACTIONS_REGION = "core/composer.actions";
const COMPOSER_STATUS_BAR_REGION = "core/composer.status-bar";
const COMPOSER_TRAILING_ACTIONS_REGION = "core/composer.trailing-actions";

/** Trilingual everyday search-matching keywords (search input matching data, not rendered UI text). */
export const WORKBENCH_ENTRY_ALIASES: Readonly<Record<string, string>> = {
  "core/composer.context-meter": "上下文 token tokens 百分比 进度条 环形 余量 容量 窗口 context percentage percent ring bar meter capacity コンテキスト トークン パーセント リング", // i18n-ignore
  "core/composer.status-workspace": "分支 git 工作区 仓库 目录 branch repo repository workspace ブランチ リポジトリ ワークスペース", // i18n-ignore
  "core/composer.status-quota": "额度 配额 用量 费用 余额 圆环 订阅 套餐 quota usage ring subscription plan balance 使用量 残高 クォータ リング", // i18n-ignore
  "core/composer.quota-ring": "额度 配额 用量 余额 圆环 订阅 套餐 quota usage ring subscription plan balance クォータ 残高 利用枠 リング", // i18n-ignore
  "core/composer.status-source": "来源 引擎 运行时 模型来源 source runtime provider engine ソース プロバイダ", // i18n-ignore
  "core/composer.open-attachments": "附件 加号 文件 图片 命令 attach attachment plus upload file 添付 プラス ファイル", // i18n-ignore
  "core/composer.add-files": "附件 上传 图片 文件 attach upload image photo file 添付 画像 アップロード", // i18n-ignore
  "core/composer.permission-mode": "权限 审批 安全 自动批准 permission approval safety mode 権限 承認", // i18n-ignore
  "core/composer.model": "模型 切换模型 llm model ai claude codex gemini モデル", // i18n-ignore
  "core/composer.plan-mode": "计划 规划 方案 plan planning プラン", // i18n-ignore
  "module/voice/dictation": "语音 听写 麦克风 说话 voice dictation mic microphone speech 音声 マイク", // i18n-ignore
  "module/voice/call": "语音 通话 打电话 实时语音 voice call live talk 音声通話 電話", // i18n-ignore
  "module/recording/online-meetings": "会议 在线会议 录音 纪要 meeting online recording オンライン会議 録音", // i18n-ignore
  "module/health/starter-prompts": "健康 引导 提示词 health starter prompts ヘルス", // i18n-ignore
  "module/health/starter-retry": "健康 重试 health retry ヘルス", // i18n-ignore
  "module/task-workspace/direction-okr": "方向 目标 归因 看板 进度 okr direction attribution metrics 目標 貢献", // i18n-ignore
  "core/composer.reference-workspace": "引用 工作区 reference workspace ワークスペース", // i18n-ignore
  "core/composer.reference-repository": "引用 仓库 代码库 reference repository git リポジトリ", // i18n-ignore
  "core/composer.reference-role": "引用 角色 reference role ロール", // i18n-ignore
  "core/composer.reference-direction": "引用 方向 reference direction ディレクション", // i18n-ignore
  "core/files.touched-only": "改动 变更 文件 touched modified changed files 変更ファイル", // i18n-ignore
  "core/conversation.tasks": "任务 待办 task tasks todo todos タスク", // i18n-ignore
  "core/conversation.share": "分享 链接 导出 share link 共有", // i18n-ignore
  "core/conversation.compact": "压缩 上下文 总结 compact summarize context 要約 圧縮", // i18n-ignore
  "core/conversation.clear": "清空 上下文 重来 clear reset context クリア", // i18n-ignore
  "core/navigation.sidebar-quota": "额度 配额 用量 费用 quota usage cost 使用量", // i18n-ignore
  "core/navigation.conversation-row-machine": "机器 电脑 设备 主机 machine computer host device マシン", // i18n-ignore
  "core/navigation.conversation-row-origin": "来源 标记 行内来源 分支来源 inline origin source badge ソース", // i18n-ignore
  "core/navigation.conversation-row-timestamp": "时间 时间戳 日期 time timestamp date 時刻", // i18n-ignore
  "core/navigation.conversation-row-secondary-hints": "提示 次级提示 副标题 摘要 hint subtitle secondary ヒント", // i18n-ignore
  "core/navigation.conversation-row-direction-badge": "方向 标识 徽标 靶心 direction badge target indicator ディレクション バッジ", // i18n-ignore
  "core/navigation.phone-messages": "手机 底部 标签栏 消息 tab mobile phone messages タブ", // i18n-ignore
  "core/navigation.phone-external-chats": "手机 底部 标签栏 外部会话 群聊 tab mobile phone external タブ", // i18n-ignore
  "core/message.usage": "用量 token tokens 费用 额度 usage cost 使用量 トークン", // i18n-ignore
};

export const WORKBENCH_REGION_ALIASES: Readonly<Record<string, string>> = {
  "core/composer.actions": "输入框 状态栏 底栏 composer status bar input 入力欄 ステータスバー", // i18n-ignore
  "core/composer.status-bar": "状态栏 底栏 分支 额度 status bar branch quota", // i18n-ignore
  "core/conversation.header": "顶栏 标题栏 header topbar ヘッダー", // i18n-ignore
  "core/navigation.sidebar-pages": "侧栏 侧边栏 功能页 导航 扩展 sidebar pages extension サイドバー", // i18n-ignore
  "core/navigation.sidebar-hover-card": "悬浮卡片 悬停 侧栏 hover card preview tooltip ホバーカード", // i18n-ignore
  "core/navigation.mobile-tab-bar": "手机 底部 标签栏 mobile phone tab bar タブバー", // i18n-ignore
  "core/message.footer": "消息 底栏 回复 message footer メッセージ", // i18n-ignore
};

const ANCHOR_UNSAFE = /[^A-Za-z0-9_-]/g;

/** Deterministic `[A-Za-z0-9_-]+` hash anchor for an Interface Layout region (compatible with compat-routes). */
export function interfaceLayoutRegionAnchor(regionId: string): string {
  return `uil-region-${regionId.replace(ANCHOR_UNSAFE, "_")}`;
}

/** Deterministic `[A-Za-z0-9_-]+` hash anchor for an Interface Layout control (compatible with compat-routes). */
export function interfaceLayoutItemAnchor(itemId: string): string {
  return `uil-item-${itemId.replace(ANCHOR_UNSAFE, "_")}`;
}

export interface ResolvedInterfaceLayoutAnchor {
  regionId: string;
  itemId?: string;
}

let anchorMapCache: Map<string, ResolvedInterfaceLayoutAnchor> | null = null;

function anchorMap(): Map<string, ResolvedInterfaceLayoutAnchor> {
  if (anchorMapCache) return anchorMapCache;
  const map = new Map<string, ResolvedInterfaceLayoutAnchor>();
  for (const region of WORKBENCH_REGIONS) {
    map.set(interfaceLayoutRegionAnchor(region.id), { regionId: region.id });
    for (const item of region.items) {
      if (item.hostProtected) continue;
      map.set(interfaceLayoutItemAnchor(item.id), { regionId: region.id, itemId: item.id });
    }
  }
  anchorMapCache = map;
  return map;
}

export function resolveInterfaceLayoutAnchor(
  anchor: string | undefined,
  regionsById?: ReadonlyMap<string, ResolvedWorkbenchRegion>,
): ResolvedInterfaceLayoutAnchor | null {
  if (!anchor || !anchor.startsWith("uil-")) return null;
  const raw = anchorMap().get(anchor);
  if (!raw) return null;
  if (!regionsById) return raw;

  const staticRegion = regionsById.get(raw.regionId);
  if (raw.itemId) {
    if (staticRegion?.items.some((entry) => entry.item.id === raw.itemId)) {
      return raw;
    }
    // When regions merge at projection time (e.g. unified composer folding status-bar and trailing-actions
    // into core/composer.actions), resolve the item against the projected region that actually owns it.
    for (const projected of regionsById.values()) {
      if (projected.items.some((entry) => entry.item.id === raw.itemId)) {
        return { regionId: projected.region.id, itemId: raw.itemId };
      }
    }
    if (
      (raw.regionId === COMPOSER_STATUS_BAR_REGION || raw.regionId === COMPOSER_TRAILING_ACTIONS_REGION) &&
      staticRegion &&
      staticRegion.items.length === 0 &&
      regionsById.has(COMPOSER_ACTIONS_REGION)
    ) {
      return { regionId: COMPOSER_ACTIONS_REGION, itemId: raw.itemId };
    }
    return raw;
  }

  if (
    (raw.regionId === COMPOSER_STATUS_BAR_REGION || raw.regionId === COMPOSER_TRAILING_ACTIONS_REGION) &&
    staticRegion &&
    staticRegion.items.length === 0 &&
    regionsById.has(COMPOSER_ACTIONS_REGION)
  ) {
    return { regionId: COMPOSER_ACTIONS_REGION };
  }
  return raw;
}

/** Form factor required to project and reveal the target region/control on the workbench canvas, if single-form-factor. */
export function requiredFormFactorForTarget(regionId: string, itemId?: string): UIPlacementFormFactor | undefined {
  if (itemId) {
    const hit = getWorkbenchItem(itemId);
    if (hit?.item.formFactors?.length === 1) {
      return hit.item.formFactors[0];
    }
  }
  if (regionId === "core/navigation.mobile-tab-bar") return "compact";
  if (regionId === "core/navigation.sidebar-conversation-menu") return undefined;
  if (regionId.startsWith("core/navigation.sidebar") || regionId === "core/usage.popover") return "regular";
  return undefined;
}

export interface InterfaceLayoutSearchMatch {
  anchor: string;
  title: string;
  hint: string;
  subtitle: string;
  score: number;
}

export interface InterfaceLayoutSearchOptions {
  /** Availability predicate matching workbench module/extension gating (defaults to `isWorkbenchEntryAvailable`). */
  isEntryAvailable?: EntryAvailabilityPredicate;
  /** Assistant manager ID used for manager-scoped module availability checks. */
  manager?: string;
  /** Override unified composer detection (defaults to `Boolean(publicPlacementsSnapshot()?.effective)`). */
  unifiedComposer?: boolean;
}

/** Searches all available Interface Layout Workbench regions and controls for Settings v2 & Cmd+K search. */
export function searchInterfaceLayoutControls(
  rawQuery: string,
  layoutCatLabel: string,
  layoutCatHint: string,
  options?: InterfaceLayoutSearchOptions,
): InterfaceLayoutSearchMatch[] {
  const q = rawQuery.trim();
  if (!q) return [];
  // Only match raw placement IDs (e.g. "conversation-row-origin", "core/navigation.conversation-row-origin")
  // when the query looks like a technical identifier, so plain words like "studio" do not spuriously match
  // unrelated internal slot IDs (e.g. "core/execution.pool-studio-actions").
  const matchTechnicalId = /[/.:_-]/.test(q);
  const isEntryAvailable: EntryAvailabilityPredicate =
    options?.isEntryAvailable ??
    ((entryId) =>
      isWorkbenchEntryAvailable(entryId, {
        isModuleEnabled: (id) => moduleOnRuntimeId(id, undefined, options?.manager),
      }));
  const unifiedComposer = options?.unifiedComposer ?? Boolean(publicPlacementsSnapshot()?.effective);
  const unifiedComposerTitle = unifiedComposer ? t("settings-ui-layout.slot_composer_unified") : null;
  const unifiedComposerDesc = unifiedComposer ? t("settings-ui-layout.slot_composer_unified_desc") : null;
  const mergedComposerSources = unifiedComposer
    ? WORKBENCH_REGIONS.filter(
        (r) =>
          (r.id === COMPOSER_STATUS_BAR_REGION || r.id === COMPOSER_TRAILING_ACTIONS_REGION) &&
          (r.items.length === 0 || r.items.some((item) => item.hostProtected || isEntryAvailable(item.id))),
      )
    : [];
  const matches: InterfaceLayoutSearchMatch[] = [];

  for (const region of WORKBENCH_REGIONS) {
    const availableItems = region.items.filter((item) => item.hostProtected || isEntryAvailable(item.id));
    // Match visibleWorkbenchRegions: omit regions whose catalog entries are all gated off (e.g. disabled module).
    if (region.items.length > 0 && availableItems.length === 0) continue;

    const isMergedComposerSource =
      unifiedComposer && (region.id === COMPOSER_STATUS_BAR_REGION || region.id === COMPOSER_TRAILING_ACTIONS_REGION);
    const isUnifiedActions = unifiedComposer && region.id === COMPOSER_ACTIONS_REGION;
    const regionTitle = isUnifiedActions ? unifiedComposerTitle! : t(region.titleKey);
    const regionDesc = isUnifiedActions ? unifiedComposerDesc! : t(region.descKey);
    const sceneLabel = t(`settings-ui-layout.scene_${region.scene}`);
    const regionAliases = isUnifiedActions
      ? [
          WORKBENCH_REGION_ALIASES[region.id],
          ...mergedComposerSources.map((src) => WORKBENCH_REGION_ALIASES[src.id]),
        ]
          .filter(Boolean)
          .join(" ")
      : (WORKBENCH_REGION_ALIASES[region.id] ?? "");

    if (!isMergedComposerSource) {
      const mergedSourceTerms = isUnifiedActions
        ? mergedComposerSources.flatMap((src) => [
            t(src.titleKey),
            t(src.descKey),
            ...(matchTechnicalId ? [src.id] : []),
          ])
        : [];
      const regionSecondary = [
        regionDesc,
        regionAliases,
        ...(isUnifiedActions ? [t(region.titleKey), t(region.descKey)] : []),
        ...mergedSourceTerms,
        ...(matchTechnicalId ? [region.id] : []),
        sceneLabel,
      ];
      const regionScore = scoreSettingsMatch(
        q,
        regionTitle,
        regionSecondary,
        [layoutCatLabel, "interface-layout", layoutCatHint],
      );
      if (regionScore > 0) {
        matches.push({
          anchor: interfaceLayoutRegionAnchor(region.id),
          title: regionTitle,
          hint: regionDesc,
          subtitle: `${layoutCatLabel} › ${sceneLabel}`,
          score: regionScore,
        });
      }
    }

    const itemRegionTitle = isMergedComposerSource ? unifiedComposerTitle! : regionTitle;
    const itemRegionAliases = isMergedComposerSource
      ? [WORKBENCH_REGION_ALIASES[COMPOSER_ACTIONS_REGION], t(region.titleKey), regionAliases]
          .filter(Boolean)
          .join(" ")
      : regionAliases;

    for (const item of availableItems) {
      if (item.hostProtected) continue;
      const itemTitle = t(item.titleKey);
      const itemDesc = t(item.descKey);
      const itemAliases = WORKBENCH_ENTRY_ALIASES[item.id] ?? "";
      const itemSecondary = matchTechnicalId
        ? [itemDesc, itemAliases, item.id, itemRegionTitle, itemRegionAliases]
        : [itemDesc, itemAliases, itemRegionTitle, itemRegionAliases];
      const itemScore = scoreSettingsMatch(
        q,
        itemTitle,
        itemSecondary,
        [layoutCatLabel, "interface-layout", layoutCatHint, sceneLabel],
      );
      if (itemScore > 0) {
        matches.push({
          anchor: interfaceLayoutItemAnchor(item.id),
          title: itemTitle,
          hint: itemDesc,
          subtitle: `${layoutCatLabel} › ${itemRegionTitle}`,
          score: itemScore,
        });
      }
    }
  }

  return matches;
}
