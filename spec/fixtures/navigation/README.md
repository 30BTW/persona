# navigation 领域夹具

本目录固化 `/api/v1/navigation` 在 `navigation_sidebar_visibility_v2` 契约下的跨端侧边栏可见性规则（[#44362](https://github.com/nwverse/persona/issues/44362)、[#44501](https://github.com/nwverse/persona/issues/44501)），供服务端（Go）与 Web、iOS、macOS、Android、HarmonyOS 客户端共同重放验证。

所有页面目录与记录均为人工构造的合成示例，不含真实账号或环境数据。

## 规则清单

| 规则 | 来源 | 覆盖用例 |
| --- | --- | --- |
| 1. 缺省或空的 `sidebar_enabled` 下，全部内置页（非 `p:` 前缀，含侧边栏 `settings` 行）默认不出现在侧边栏与「更多」中，仅扩展页默认可见。 | `docs/protocol/protocol.md` "Navigation"、`server/internal/assistant/navprefs/sidebar.go`、`web/src/lib/sidebar-pages.ts` (`arrangeSections`) | `fresh_account_all_builtin_hidden` |
| 2. 已升级的老账号即便保留历史 `pages`（`order`/`shown`/`hidden`/`groups`/`assign`）与 `sidebar_omitted`，在未显式写入 `sidebar_enabled` 前仍全部隐藏内置页；不得从旧 `pages.shown` 自动推断开启。 | `docs/protocol/protocol.md` "Navigation"、`server/internal/assistant/navprefs/navprefs.go` (`Apply`) | `upgraded_account_with_legacy_pages_arrangement_hides_all_builtin` |
| 3. 显式写入 `sidebar_enabled` 的内置页（含 `settings`）按既有 `pages` 排序与 `shown`/`hidden`/分组归属渲染；扩展页仍由 `sidebar_omitted` 控制隐藏。 | `server/internal/assistant/navprefs/sidebar.go` (`EditSidebarEnabled`)、`web/src/lib/sidebar-pages.ts` (`arrangeSections`) | `explicit_opt_in_builtin_and_settings_respects_order_and_groups` |
| 4. 恢复默认写入 `sidebar_enabled: []` 后，所有内置页重新回到隐藏状态，且不依赖清空历史 `pages.shown`。 | `server/internal/assistant/navprefs/navprefshttp/routes.go`、`web/src/views/settings-v2/AppearancePagesCard.tsx` | `reset_clears_sidebar_enabled_and_restores_all_builtin_hidden` |

## JSON 结构与缺省语义

`sidebar-default-hidden.json` 采用顶层 `{"version": 1, "capability": "navigation_sidebar_visibility_v2", "description": "...", "cases": [...]}`：

- `cases[].name`：领域内唯一的英文 `snake_case` 用例名。
- `cases[].description`：中文一句话规则说明。
- `cases[].source`：规则出处（文档章节、Go 与 Web 实现路径）。
- `cases[].input.catalog`：当前账号/环境可用的导航页面目录，元素为 `{"k": "<key>", "group"?: {"id": "<id>", "title": "<title>"}}`。
- `cases[].input.record`：`/api/v1/navigation` 返回的 `navprefs.Record` 子集，可包含 `pages`、`sidebar_omitted`、`sidebar_enabled`；省略字段等价于未配置（`sidebar_enabled` 缺失与 `[]` 均视为无内置页显式开启，但 Go 层仍保留 `nil` 与空切片在部分写入 `Apply` 中的区分）。
- `cases[].expected`：
  - `shown`：侧边栏主列表（所有分组展开后按顺序）渲染的页面 key 列表。
  - `more`：「更多」折叠区按顺序渲染的页面 key 列表。
  - `visible_keys`：侧边栏与「更多」中全部可见页面的规范化顺序 key 列表。

## 比较方法与验证命令

- 比较方法：按数组顺序精确比对 `shown`、`more`、`visible_keys`；服务端同时校验每个用例的 `input.record` 满足 `navprefs.Record.Check()`。
- 服务端（Go）：`cd server && go test -count=1 ./internal/assistant/navprefs -run TestSidebarDefaultHiddenFixture`
- Web（TypeScript / Vitest）：`cd web && npx vitest run src/lib/ui-placements-behavior-fixtures.test.ts`

## 新增用例

新增跨端可见性规则或边界场景（例如别名规范化、扩展页与内置页混合隐藏）时，在 `sidebar-default-hidden.json` 的 `cases` 中补充带完整 `name`、`description`、`source`、`input`、`expected` 的条目，更新本 README 的规则清单，并同时运行上述 Go 与 Web 校验命令确认一致。
