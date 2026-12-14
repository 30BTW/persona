# Task cards: a comparison and merged design for iOS and Web

Status: P1–P7 are decided (2026-11-12, all as recommended; see §5) and implementation follows this draft (#5569). The Web side is implemented; the per-item status is in §7. For iOS, see the iOS line at the end of §7.

**P3 replaced on 2026-11-15** (#8237): a task has one card in the chat, its hand-off card from when it was handed out; how it ended (done, stopped, failed, interrupted) is no longer a card but its row in In Progress, Needs You or, once finished, Finished (#10922; In Progress's Just Finished group until then). See `docs/design/DESIGN_SYSTEM.md` 4.8.0 and `docs/design/DECISIONS.md`. §3.3's conclusion cards and P3 below are kept as history.
Comparison baseline: `origin/main` @ `d6b446fcea` (2026-11-12). Screenshots live in [`task-cards/`](task-cards/); the data comes from `scripts/mock/mock_hub.py`
(`MOCK_TASKS=1 MOCK_TASKS_CUT=1 MOCK_USAGE_LIMIT=1 MOCK_TODO_ASKS=1 MOCK_TASK_DECISION=1`); iOS is the iPhone 17 Pro simulator (iOS 26.0, English),
Web is a local vite page at a 430 px viewport width (phone width, comparable with the iPhone), one screenshot each in light and dark.

## 0. A correction first: where the two ends draw "task cards" now

The previous comparison took `TaskCard` and `ReceiptCard` to be the main cards in the chat. Reading the call sites this round shows that is not so (the table below is the state before #5569; Web's conclusion cards have been restored and the dead code removed, see §7):

| What to look at | Where Web draws it now | Where iOS draws it now |
| --- | --- | --- |
| Plan card (waiting to start) | `PlanCard` in the **Needs you tray** (`NeedsYouRow`); in chat, an open plan is not drawn when `simplified` | The Needs You tray (`AssistantActionBar`) and chat (`FeedLine` → `PlanCard`) |
| Started tasks / plans | A "hand-off card" in chat (`TaskHandoffs` / `PlanHandoffs`: arrow icon, title, NEW, time and status; tapping it opens the Agent page) | `DispatchedTaskLinks` in chat (`TaskOpenButton`, "Dispatched: <title>") |
| Progress while running | Rows in the **In progress tray** | Rows in the In Progress tray |
| Conclusion (done / stopped / failed) | **Not drawn** in chat, except the "interrupted by the model service" kind (`interruptLook`); the rest rely on the hand-off card's status word (since #5569 all four states are drawn, see §3.3) | `ReceiptCard` in chat, four kinds: done / stopped / failed / interrupted |
| Needs your decision | `TaskDecision` in the Needs you tray; `AcceptRow` on the morning briefing card | `BriefAcceptRow` in the tray (the same component the morning briefing card uses) |

`TaskCard` and `TaskLine` in `web/src/views/assistant/Tasks.tsx`, and `TaskCard` and `TaskLine` in iOS `TaskViews.swift`,
have no call sites on the production path (Web reaches them only when `FeedLineView` runs without `simplified`, while `ChatView` always passes `simplified`; iOS has no `TaskCard(` instantiation anywhere in the repo);
only tests use them. Items in the previous checklist such as "failure card is missing Retry" and "Web plan progress row / orphan row" compared these **dead-code** paths; this draft no longer counts them as differences;
P7 is decided and the Web side has deleted them (§7). **Correction**: `OutcomeReceipt`, `ReceiptCard` and `InterruptedReceipt` are not dead code: `ReceiptCard` has always been live;
it only returned nothing for non-interrupted receipts under `simplified`; since #5569 it draws all four states.

What follows compares item by item the surfaces that are **actually visible in production**.

## 1. The previous round's "needs verification" items, checked

| Item | Finding |
| --- | --- |
| Directory chip | Both ends agree: each shows only the last segment of the directory path (Web `cwd.split("/").at(-1)`, iOS `task.project`); the screenshots all show `weather` (`web-plan-open-*`, `ios-plan-open-*`) |
| Whether the permission chip is always shown | **Always shown on both ends** (the screenshots all show "Can edit files"). The previous round's "iOS shows it only in read-only mode" claim was wrong; in read-only mode both ends replace it with "Read-only". It is no longer a difference |
| Web failure copy | "Didn't start: <reason>", in red, below the hand-off card (`web-handoff-failed-*`) |
| Web green / red / orange values | See the §4 token table. Note that Web light mode's `--red-tint` is `#f7f8f9`, almost neutral gray, so the failure conclusion card shows no visible red in light mode |
| Whether iOS has Later / Don't handle (the Web action referred to as "Dismiss"; its actual wording is Don't handle) | The task decision row does not: there is no corresponding write-API call in `apple/Persona/Views/Assistant/Tasks` or `TasksStore`; Web's `TaskDecision` has Later (defers only for this browser session) and Dismiss (persisted, undoable). I did not expand and inspect every item in the "Actions" menu one by one |

## 2. Differences, trade-offs and reasons

Criteria (listed in no order of priority): **one-handed use** (reachable by the thumb, large enough targets, no need to expand first and then tap), **information density**, **consistency across the two ends**, **discoverability** (it is obvious that something is tappable and what the next step is).
Neither end is taken as the default reference.

### D1 Progress rows: where the status word sits

- iOS: title on the left, status word **right-aligned into a column**, in gray; the second line says what is being done.
- Web (before #5569): the status word follows the title directly (same line, small gray text), and the second line says what is being done; the icon at the row end is not uniformly `›`: completed is a green check,
  needs_you / interrupted / usage limit / failed (`blocked`) get the orange ⓘ, and only the rest get `›`.
- **Choose iOS's right-aligned status column together with Web's trailing `›`.** The trailing slot has a fixed width: every openable row gets `›`, completed gets a check, and only usage limit gets the orange ⓘ
  (needs_you / interrupted / failed change to `›`, no longer ⓘ). For status-word colors see §3.2.
- Reason: the status is what you compare at a glance, and a right-aligned column is easier to scan than one following titles of unequal length (density, one-handed scanning); iOS rows give no "tappable" affordance at all, while Web's `›` makes it obvious at a glance that the whole row is tappable (discoverability). When a long title is truncated, Web's title-following status word gets squeezed out; the right column does not.

### D2 Status words

- iOS: Starting / Working / Usage Limit / Unread / Needs You / Interrupted · N agents (Title Case).
- Web: Not started / Working / Usage limit / Unread (sentence case).
- **Choose iOS's `Starting`; each platform keeps its own capitalization convention (iOS Title Case, Web sentence case); consistency is not forced.**
- Reason: this state means "about to start right away"; calling it `Not started` makes people think it is stuck. A task that genuinely failed to start is a different state (`Didn't start: <reason>`). Capitalization is a platform convention (the HIG calls for Title Case on buttons / labels); forcing the two to match would look awkward.

### D3 Usage-limit color and information

- iOS: a gray dot plus "Usage Limit"; no second line with the reason and no reset time.
- Web (before #5569): an orange clock plus "Usage limit"; the tray row's second line is the agent's last sentence (coincidentally "You've hit your usage limit."),
  with **no** reset time (reset times appear only on the To-dos page, the task board and the `TaskDock` tooltip), and the row end has the orange ⓘ.
- **Choose Web.** Draw the clock in the `caution` role color (iOS `Theme.caution`, Web `--orange`), and put the reason and reset time on the second line.
- Reason: a usage limit is a state the user can act on (wait, switch account, continue), and a gray dot reads like "ended"; the reason and reset time are the only basis for deciding whether to wait.

### D4 Needs you tray: compact rows vs inline expansion

- iOS: progress rows are **compact rows** (title + status + one or two summary lines); plan cards, message cards and briefing rows are **expanded** in the tray, and when a decision row cannot fit its buttons they fold into the "Actions" menu;
  the tray window is short (about 280 pt), showing 2–3 rows per screen.
- Web: some rows are drawn already expanded as answerable cards (plan approval, option questions and Bash approval all happen in place, with buttons at the card bottom), and a single card is taller than a screen; others (Agents with no questions,
  tasks that are merely waiting, failed rows) are a single compact line. Neither end is uniformly compact or expanded.
- **Choose neither alone; make it "folded rows plus one-tap expansion to answer in place"**: compact rows by default (iOS density); tapping the row or its primary button expands it in place into a Web-style answerable card, which folds back after the answer.
- Reason: in one-handed use, once there are many things to answer, Web's full expansion pushes the later cards off screen and forces constant scrolling; iOS's compact rows cost one extra tap and one page transition per question. Folding plus in-place expansion keeps both advantages. This has product implications; see P2.

### D5 Plan card (waiting to start)

Both ends have almost the same structure: a small heading (icon + "Start like this") → task title (multiple tasks are numbered) → chip row (machine / directory / model / permission) → why → "Start these directly" → button row. The differences:

| Aspect | iOS | Web | Choice |
| --- | --- | --- | --- |
| Button-row position | Follows the content; when the card is long, the row scrolls off screen (iOS to add) | `sticky bottom-0`; when the card is taller than the tray the buttons stay pinned to the tray bottom (#3822) | **Web**: in one-handed use the buttons scrolling away is the worst outcome |
| Button width | Start already fills the width (`maxWidth: .infinity`); the other two fit their content | Start fills the width; the other two fit their content | The same; no change needed. The real gaps are the bottom pinning and the brief below |
| Start-directly option | Round checkmark + "Start These Directly" | Square checkbox + "Start these right away from now on" | **Use each platform's native control; use Web's copy**: "from now on" makes clear this is a persistent preference, not just for this time |
| Title font size | `bodyStrong` (17 semibold) | 14.5 px semibold | Each keeps its own; see §4 (Web's overall type size is one step smaller than iOS's; this is a platform difference, not an error) |
| Brief / workspace | None | The card has a folded `task.brief` and workspace editing | **Web**: before starting, the criteria the task is accepted against are visible; iOS to add |

### D6 Started tasks in chat (the hand-off card)

- iOS: a button-styled row, "Dispatched: <title>"; with multiple tasks it first says "Dispatched N" and then lists the titles.
- Web: a card: arrow icon, title, NEW badge, time, **status** (Working / Unread…), and ↗ at the top right; when it fails, a red line below gives the reason.
- **Choose Web's card form** (with status and time).
- Reason: after a task is dispatched, what users most want to know is "how is it going now"; iOS's row has only the title, so they have to tap in to learn it, while the Web card shows status changes right in the chat. (iOS screenshots: `ios-handoff-receipt-*`; every one contains the "Dispatched: <title>" row, a full-width gray-background button with only the title and "Open ›", no status and no time.)

### D7 Conclusion cards: whether to draw them and what they look like

- iOS (screenshots `ios-handoff-receipt-{done,stopped,failed,interrupted}-*`): `ReceiptCard`: a left icon (✓ green / clock gray / ✕ red) plus a title ("X is done / stopped, not done yet / didn't start / was interrupted") plus a summary of at most 4 lines (Markdown links) plus two buttons, "PR" and "View"; the background is the status color at 12% opacity, and stopped uses gray.
- Web (`OutcomeReceipt`, live, but short-circuited in chat when `simplified`): the same structure, plus a "Show all" expansion, Copy / Quote and an acceptance-hint line;
  before #5569 production drew only interrupted batch cards.
- **Choose: both ends draw conclusion cards, with iOS's structure plus Web's "Show all" and Copy / Quote.** For Web this is a restoration; for iOS it adds two small features.
- Reason: the conclusion contains the agent's last message and the PR, the task's deliverables; with only the hand-off card's status word, users cannot see "what was done" in the chat and have to go looking on the Agent page. A summary truncated to 4 lines with no way to expand it is iOS's current gap. Whether Web deliberately removed conclusion cards is covered by P3.

The unified specification for the four conclusion states is in §3.3.

### D8 Needs your decision: row layout

- iOS: `BriefAcceptRow` uses `ViewThatFits`: when the buttons fit they stay on one row; when they do not, they fold into the "Actions" menu; the text takes the full row width.
- Web: `AcceptRow` puts text on the left and buttons on the right on the same row; at 430 px width the text is squeezed to about four characters per line (`web-brief-to-verify-*`, the 「选缓存方案」 item). <!-- i18n-ignore -->
- **Choose iOS's `ViewThatFits`; on narrow screens Web moves the buttons below the text (stacked) instead of folding them into a menu.**
- Reason: squeezing the text into a narrow column is an obvious defect; readability comes first. Folding the buttons into a menu costs one extra tap for the primary action (Accept / Take recommendation); in one-handed use it is better to stack the buttons below with the primary button full width. iOS is advised to make the same change: stack when they do not fit, rather than using a menu.

### D9 Needs your decision: Later / Don't handle

- iOS: none (the decision row has neither Later nor Don't handle; the reply draft has a "Do not handle").
- Web: **Later** (defers only for this browser session) + **Don't handle** (persisted, undoable, `assistant-tasks.dismiss_draft`; Chinese 「稍后 / 不处理」, Japanese 「あとで / 対応しない」), pinned to the bottom. <!-- i18n-ignore -->
- **The unified wording is Later / Don't handle** (Web already uses it; it is not "Dismiss"): **Don't handle** is persisted and undoable (hub `POST /todos/{id}/decision-dismiss`
  and `decision-undo-dismiss`), while **Later** only defers within this App session, scoped per decision round; iOS should add both, and the reply draft's "Do not handle" should become "Don't handle".
- Reason: when a decision item is not something the user wants to deal with right now, answering cannot be the only way, otherwise it keeps occupying the Needs you count forever (see #3804). An undoable "Don't handle" is lighter than a confirmation dialog.

### D10 Color: the failure and interruption background fill

- iOS: the failure / interruption card background = `danger` at 12% opacity; in both light and dark mode it is a red fill.
- Web: `--red-tint`, `#f7f8f9` in light mode (almost gray) and `#1f2022` in dark mode (almost black); red appears only on icons and text. `--red-tint` is **deliberately** neutral
  (a comment in `styles.css`; `theme-contrast.test.ts` and `extension-theme.test.ts` pin it equal to `--inset`; about 45 files use it).
- **Choose iOS: the background uses `danger` at 12%.** When implementing, **do not change `--red-tint`**; add a new token `--danger-wash` (a 12% mix of `--red`), used only for failure / interruption conclusion cards and
  failed rows in Needs you (see §4.4 and §7).
- Reason: failure is a state that needs the user's attention; being indistinguishable from ordinary gray cards in light mode is a defect. Mixing the same semantic color at the same ratio on both ends also makes the token table straightforward.
  Contrast (measured, WCAG): 12% red over a light canvas gives `--red` 4.31, `--ink-2` 4.37 and `--ink-3` 4.12, all below 4.5; over a light surface the ratios are 4.78 / 4.85 / 4.57.
  So the **text on failure / interruption cards and on failed tray rows always uses `--ink`** (above 11:1 on both canvas and surface, pinned by `theme-contrast.test.ts`); `--red` and `--accent` are both below 4.5 on a light canvas (`--accent` is only 2.7–3.0 on the 12% red background), so they are used only for icons, and Retry / Remove are also set in `--ink`.

### D11 Corner radii, spacing and font sizes

- iOS card radius 14, controls 10, bubbles 20; Web card radius 10, controls 8.
- **Each platform keeps its own radii**, but the token table records them as "the same role"; equal values are not required. iOS's large radii are the system style; using 14 on Web would look loose at desktop density.
- Padding: cards on both ends are 16 (iOS `Space.l`, Web `p-4`); gaps 8 / 12 correspond to `Space.s` / `Space.m`, already matching.
- Font sizes: Web's hard-coded `text-[14.5px] / [13px] / [12px] / [12.5px]` must be consolidated into named tokens (§4), otherwise consistency cannot be checked; the `12.5px` step has no iOS counterpart and is merged into 12 or 13.

## 3. The merged card structure

### 3.1 Plan card (waiting to start)

```
┌──────────────────────────────────────────┐
│ ☰ Start like this            (label,caption strong, secondary)
│ ① Task title                 (heading / 14.5 semibold)
│   [Machine] [Directory] [Model] [Permission]  (one chip row, wraps; in read-only mode the permission chip becomes an accent "Read-only" chip)
│   Why this arrangement       (caption, secondary)
│   ▸ Acceptance-criteria brief (folded; already on Web, iOS to add)
│ ② … (multiple tasks: numbering + divider)
│ ☐ Start these directly from now on
├──────────────────────────────────────────┤  ← pinned to bottom
│ [   Start / Start N tasks   ] [Edit] [Don't start]
└──────────────────────────────────────────┘
```

Field order follows Web (Web also has the brief and workspace); the button row is pinned to the bottom and the primary button fills the width. Once started, or dismissed with Don't start, the card collapses to one small line ("Started N tasks" / "Not started · N tasks"); a failed task gets a separate red line.

### 3.2 Progress rows of running tasks (tray) and the hand-off card

```
Progress row:  [status mark]  Title          Status word (right column)  ›
                              Second line: what is being done / reason / reset time
Hand-off card:  [↳]  Title  [NEW]                                  ↗
                🕐 11 min · status word
                (failure: Didn't start: <reason>, in red)
```

| State | Mark | Status word / color | Second line |
| --- | --- | --- | --- |
| Working | Spinner (`ai`) | Working, secondary | What is being done, one line; number of background tasks |
| Starting | Hollow circle + `caution` dot | Starting, secondary | PR number / "Starting the agent" |
| Needs you | Filled `caution` dot | Needs you, `attention` / `cautionText` | What the task is waiting for ("Waiting for your answer" or the question itself); a 1.5 pt `danger` outer ring around the row only in card form |
| Usage limit | Clock, `caution` | Usage limit, `caution` | Reason + reset time; trailing ⓘ |
| Interrupted | ⓘ, `danger` | Interrupted, `danger` | Interruption reason |
| Failed to start | ⓘ, `danger` | Didn't start, `danger` | Reason |
| Unread / Done | ✓, `positive` / secondary | Unread / Done | Last sentence (one line) |

### 3.3 Conclusion cards (four states)

```
┌──────────────────────────────────────────┐
│ [Icon]  Title (done / stopped / didn't start / interrupted)
│         Summary (Markdown, 4 lines; "Show all" appears when the summary does not fit)
│         [PR #N]  [View]      (on failure: [Retry]; the PR opens in an in-app link card)
│         (while under review: one gray line, "Waiting for review · N criteria")
└──────────────────────────────────────────┘
```

| State | Icon | Background | Buttons |
| --- | --- | --- | --- |
| Done | Filled ✓, `positive` | `positive` 12% | PR, View |
| Stopped (not done yet) | Clock, secondary | `Fill.well` / `--field` | PR, View |
| Failed to start | Filled ✕, `danger` | `danger` 12% (Web `--danger-wash`) | Use <launcher> instead (when offered), Retry |
| Interrupted | Filled ✕, `danger` | `danger` 12% (Web `--danger-wash`) | Continue, View |

Failed-start remedies (#10452): the alternative launcher comes first only with `task_retry_launcher` and plan-task `retry_with`, on its own measured full-width row so its complete label never squeezes Retry / Remove; the ordinary Retry / Remove row keeps its old layout and Retry needs no `plan_id`. A `shell_waiting` question appears above those actions only with `todo_start_answer` and a live `kept_until`, using the shared choice-card pattern in `DESIGN_SYSTEM.md` 3.3. The task answer restarts the task on the hub and never resends chat messages.

### 3.4 Needs your decision

```
Title                                  (secondaryMedium / 14 medium)
One-line conclusion (verdict)          (caption)
Recommended: …                         (caption secondary)
Waited 2 h · from Agent …
Narrow screen:  [ Open ]  [ Later ]  [ Don't handle ]
                [      Take recommendation (full width, primary button)      ]
Wide screen:  text on the left, buttons on the right (as now)
```

## 4. Shared token table for both ends

For the same role, each end uses its own platform's values; the purpose of the table is **one name for each role**. When implementing, add `--role-*` / `text-*` aliases in Web's `styles.css`; on iOS, use directly what already exists in `Theme`.

### 4.1 Font sizes

| Role | iOS `Theme.Font` | iOS default pt | Web today | Suggested Web class |
| --- | --- | --- | --- | --- |
| Card title | `bodyStrong` (body semibold) | 17 | `text-[14.5px] font-semibold` | `text-card-title` (14.5) |
| Body / summary | `body` / `secondary` | 17 / 15 | `--chat-body` 15 / `--chat-secondary` 14 | Keep as-is |
| Row title | `secondaryMedium` | 15 medium | `text-[14.5px] font-semibold` | `text-row-title` |
| Meta (time, location) | `caption` | 13 | `text-[12px]` / `[12.5px]` / `[13px]` mixed | `text-meta` (13); merge 12 / 12.5 into it |
| chip / label / count | `label` | 12 | `text-[12px]` | `text-label` (12) |
| Secondary meta (the Inbox event page's state lines, times and section labels) | `label` / `caption` | 12 / 13 | `text-[11.5px]` | `text-submeta` (11.5; font size only, no line height) |
| Emphasized small text (button-style links) | `captionStrong` | 13 semibold | `font-semibold text-[12.5px]` | `text-meta font-semibold` |
| Code / path | `code` | 13 | `font-mono` | Keep as-is |

Hard-coded px font sizes (`text-[13px]` and the like, about 3400 occurrences) are not changed right away, but their number may only fall, never rise: `scripts/ci/web_font_ratchet.py` (its baseline is
`scripts/ci/web_font_baseline.json`; it runs from `scripts/ci/guards.sh`, and `docs/operations/testing.md` explains it). The aliases such as `text-card-title` in the table above
have not yet been added to `styles.css`; only this check has landed so far. Adding the aliases and replacing the sizes step by step is later work.

### 4.2 Spacing

| Role | iOS `Theme.Space` | pt | Web |
| --- | --- | --- | --- |
| Compact | `xs` / `sm` | 4 / 6 | `gap-1` / `gap-1.5` |
| Inline | `s` | 8 | `gap-2` |
| Grouping inside a card | `m` | 12 | `gap-3` |
| Card padding, page margins | `l` / `Space.page` | 16 | `p-4` / `px-4` |
| Between sections | `xl` | 24 | `gap-6` |

### 4.3 Corner radii

| Role | iOS `Theme.Radius` | Web |
| --- | --- | --- |
| badge / chip (capsule) | `badge` 6 / capsule | `rounded-full` |
| Controls, small inline blocks | `control` 10 | `--radius-control` 8 |
| Card | `card` 14 | `--radius-card` 10 |
| Bubble | `bubble` 20 | `rounded-[12px]` (user bubbles), `[18px]` (Web's routing bubbles) |

### 4.4 Role colors (light / dark)

| Role | iOS | iOS value | Web variable | Web value |
| --- | --- | --- | --- | --- |
| Accent (tappable) | `Theme.accent` | system blue | `--accent` | `#0285ff` / `#3d9aff` |
| Success | `Theme.positive` | `#248A3D` / `#30D158` | `--green` | `#107638` / `#6dd697` |
| Danger | `Theme.danger` | `#D93A3A` / `#FF5F57` | `--red` | `#bd3038` / `#ff9499` |
| Caution (dots, icons) | `Theme.caution` | `#F08A00` / `#FF9F0A` | `--orange` | `#a64c00` / `#eea66d` |
| Caution (text) | `Theme.cautionText` | `#B35400` / `#FF9F0A` | `--attention` | `#8f5c00` / `#f1b969` |
| AI / working | `Theme.ai` | `#5B4FD6` / `#9C94FF` | `--ai` | `#5b4fd6` / `#9c94ff` (**same on both ends**) |
| Secondary text | `.secondary` | system | `--ink-2` | `#62656b` / `#a5a8ad` |
| Tertiary text | `.tertiary` | system | `--ink-3` | `#66696f` / `#979aa0` |
| Recessed fill (rows, inputs) | `Theme.Fill.well` | quaternary system fill | `--field` | `#f2f2f3` / `#2b2c2f` |
| Success fill | `positive` 12% | — | `--green-tint` | `#e8f5ed` / `#3dbb7224` |
| Danger fill | `danger` 12% | — | `--danger-wash` = `color-mix(in srgb, var(--red) 12%, transparent)` (#5569); `--red-tint` stays unchanged, still `#f7f8f9` / `#1f2022` | See D10 |

The green, red and orange values differ between the two ends (only the AI purple is the same); each end tuned its own values for contrast, so matching every value is not required. What is consistent is the **role** and **where that role is used**.
Web's light-mode `--orange` `#a64c00` is much darker than iOS's `caution`, closer to `cautionText`; Web has no variable corresponding to `Theme.caution` (the bright orange used for icons), so adding a `--caution` is recommended.

### 4.5 Motion

Keep as-is: iOS `Theme.Motion.state` (0.25 s), `layout` (0.3 s); Web keeps `duration-150/200`, and `prefers-reduced-motion` is already handled by `motion-reduce`; no change.

## 5. 拍板点（已定）

2026-11-12 用户拍板：P1–P7 全部按下面的推荐执行。每条后面写了落地时的具体做法。

- **P1 拍板行：窄屏堆叠还是收菜单（D8）。** 推荐：堆叠，主按钮满宽。依据：菜单让主操作多一次点击。
  **已定：堆叠，主按钮满宽；两端都做，iOS 去掉「Actions」菜单收纳。** 窄屏时文字占满宽，次要按钮一行（Open、Finish now、Later、Don't handle，放不下就换行），主按钮在它们下面独占一行满宽（§3.4）；宽屏不变。Web 的 Later / Don't handle 通过 `AcceptRow` 的 `secondary` 插进这一行。
- **P2 Needs you 托盘形态（D4）：紧凑行、内联展开、折叠行 + 原地展开。** 推荐：折叠行 + 原地展开。依据：单手滚动成本和答一道题的点击数两头都不吃亏。代价：要在 iOS 托盘里做可展开的行，工作量最大的一项。
  **已定：折叠行 + 原地展开，两端统一。** 默认全部折叠（只有一行时也不自动展开）；点行或行尾的 chevron 在原地展开成完整可答的卡；答完后折叠 / 消失。展开状态的键带着这一轮的标识（任务的 review / ask 时间、Agent 的问题 id），同一个任务再问一次时回到折叠；展开后卡里不再重复标题（行头就是标题）。
  对话自己的问题 / 权限卡（已经在聊天底部）的行保持原来的「关掉托盘并滚到那张卡」。
- **P3 Web 是否恢复聊天里的结论卡（D7）。** 推荐：恢复，结构取 iOS，加「Show all」。依据：结论是交付物，状态字不替代它。若当时去掉是有意的（避免和交接卡重复），则改成「交接卡在做完后展开成结论」，同样要把摘要带出来。
  **已定：Web 恢复聊天里的结论卡（done / stopped / failed / interrupted 四态），结构取 iOS，加「Show all」和 Copy / Quote；iOS 也补「Show all」和 Copy / Quote。**
- **P4 Later / Don't handle 的语义（D9）。** 推荐：「不处理」落库可撤销，Later 只推迟当前会话；iOS 补。需要确认 iOS 的「Do not handle」（回复草稿用）和这里是不是同一个概念，要不要统一成一个词。
  **已定：「不处理」落库可撤销，Later 只推迟这次 App 会话；iOS 补上。统一的词是 Later / Don't handle（稍后 / 不处理，あとで / 対応しない），
  iOS 回复草稿的「Do not handle」改成「Don't handle」。**（可逆：若要字面的「Dismiss」，要改两端界面、`docs/assistant/todos.md`、`protocol.md`、
  本文件和 `DESIGN_SYSTEM.md`、e2e 脚本。）
- **P5 失败底色（D10）。** 推荐：Web 的 `--red-tint` 重新取值。这是改已有界面的样子，按仓库约定属于「按用户明确要求改」，需要你确认才算。
  **已定：底色用 `danger` 12% 混色，和 iOS 一致；落地为新 token `--danger-wash`，`--red-tint` 不动**（它是有意中性的，被两个测试钉着，
  约 45 个文件在用；12% 红叠在浅色画布上文字对比度不到 4.5，聊天里的失败 / 中断卡因此用 `--ink` 写字，见 D10）。可逆。
- **P6 token 表是否进仓库作为双端约束。** 推荐：先放在文档里，Web 侧加 `scripts` 检查写死的 px 字号只能减少（仿 iOS 的 `TokenRatchetTests`），不立刻改页面。
  **已定：token 表先放文档；Web 加写死 px 字号只减不增的检查（baseline / ratchet）。**
- **P7 清理死代码。** Web 的 `TaskCard` / `OutcomeReceipt` / `TaskLine` 和 iOS 的 `TaskCard` / `TaskLine` 要不要删，还是 P3 恢复时复用。推荐：P3 定了再决定；定之前不删。
  **已定：P3 落地后，删掉两端确实不再使用的旧卡片组件（如 iOS 未实例化的 `TaskCard`）。**

### 5.1 iOS 落地状态（#5569，PR-B）

| 项 | iOS 状态 |
| --- | --- |
| P1 拍板行窄屏堆叠 | 已做：`BriefAcceptRow` 去掉「Actions」菜单，次要按钮一排（放不下就换行），主按钮独占下一行满宽（主按钮在下，跟 §3.4 的图；DESIGN_SYSTEM 3(c) 写的是主按钮在上，这里以设计稿为准） |
| P2 Needs you 折叠行 + 原地展开 | 已做：计划、回复草稿、有未答 ask 的任务三类行默认折叠，点行或箭头原地展开成完整卡；不自动展开单独的一行；会话自己的提问行仍然是「关托盘去看底部卡」。展开的卡留在视图树里（折成 0 高度），计划卡的勾选和草稿的编辑不丢 |
| P3 / D7 结论卡 | 已做：Show All / Show Less、Copy / Quote（⋯ 菜单）、失败 Retry、中断 Continue（用量限制会自己续的不给 Continue） |
| P4 一对词 | 已做：Later / Don't handle（稍后 / 不处理，あとで / 対応しない）；拍板行的 Later 只在本次 App 运行内，Don't handle 落库、可撤销（6 秒 Undo） |
| §3.1 计划卡 | 已做：Start 满宽、放不下时 Edit / Don't Start 换到下一行；brief 折叠显示；托盘里按钮钉在列表下方；「Start these directly from now on」 |
| §3.2 进度行 / D3 | 已做：状态词右列带色、行尾 ›、第二行（用量限制 = 原因 + 重置时间，橙色时钟）、Starting 空心圈 + caution 点 |
| D6 交接卡 | 已做：`DispatchHandoffCard`，**一个任务一张卡**（Web 是每个 Agent 一张，120 秒内合并）；这是可接受的差别 |
| P7 清理 | 已做：`TaskCard`、`TaskLine`、`TaskNowLine`、`TaskSentList`、`TaskProgressLine`、`TaskOpenButton` 已删；`SentToAgents.takenIn` / `shown` 没动，但 App 里本来就没有调用它们（交接消息一直按普通消息画成 exchange 行），所以这次没有消息消失；要让交接卡列出它们是后续的事 |
| 与 Web 的已知差别 | iOS 的 usage limit 状态不加 10 分钟宽限（共用的 `entries` fixture 不认）；宽限只用在第二行的重置时间和结论卡上 |

## 6. 局限

- iOS 聊天里的交接卡和四种结论卡的截图是在 mock hub 上逐个回答掉待处理的批准 / 选项题之后，滚动聊天流截到的。done / stopped 来自同一条回执，做法是在 mock hub 上把对应待办标成完成（`PATCH /api/v1/todos/{id}` `{"done":true}`）后再截；interrupted / failed 用 `MOCK_TASKS_CUT=1` 的数据。
- iOS 的「Dispatched」行截到的都是已有 mock 数据里的任务，没有单独造「运行中 / 需要你」状态的交接行；这两种状态的进度在托盘截图里。
- Web 的结论卡（`OutcomeReceipt`）在 #5569 之前线上不画，所以对比用的截图里没有它；§3.3 的样子是按源码和 iOS 的实际样子合成的设计。
  落地后的截图在 `task-cards/web-*-after-*`（见 §7）。
- 只看了英文；中文和日文的文案长度没有对比。
- D10 的建议色最初是估的；实现时按 WCAG 算过（见 D10 的数字），`theme-contrast.test.ts` 钉住了 `--danger-wash` 的对比度。

## 截图索引

`task-cards/` 下，每项深浅色各一张（`-light` / `-dark`）：

- `ios-plan-open-*`、`web-plan-open-*`：计划卡（待开始）
- `ios-tray-progress-*`、`web-tray-progress-*`：In progress 托盘（working / starting / usage limit / unread）
- `ios-tray-needs-top-*`、`web-tray-needs-*`：Needs you 托盘
- `web-handoff-working-*`、`web-handoff-failed-*`：Web 聊天里的交接卡（运行中 / 没起来）
- `ios-handoff-receipt-{done,stopped,failed,interrupted}-*`：iOS 聊天里的「Dispatched」行和结论卡的四种状态
- `web-brief-to-verify-*`：早报里的拍板行（看 D8 的窄屏挤压）
- `task-cards/impl/web-<状态>-<before|after>-<light|dark>.png`：#5569 Web 一侧的前后对比（430 px，对着 mock hub）：`tray-needs`、`decision-row`（展开的拍板行）、`failed-row`、`handoff-failed`（交接卡「Didn't start」）、`expanded-ask`、`expanded-plan`、`tray-running`、`receipt-interrupted`

## 7. 实现状态（#5569）

Web 一侧（本 PR）：

| 项 | 状态 | 做法 |
| --- | --- | --- |
| P3 结论卡 | 已实现 | `FeedLineView` 的 `simplified` 分支对所有 `receipt` 画 `ReceiptCard`（done / stopped / failed / interrupted）；`review`、`report` 仍不画。失败卡保留 Retry，Copy / Quote 保留；交接卡在同一任务有失败结论卡时只写「没开起来」，原因在结论卡里（一个 Agent 一张交接卡，不重复原因）。`ReceiptHookOrder.test.tsx` 守住 hook 顺序（#5422） |
| P1 拍板行 | 已实现 | `AcceptRow` 套一层 `@container`；窄于 `md`（28 rem）时文字满宽、次要按钮一行、主按钮满宽独占一行；`stacked` 一直如此 |
| §3.2 / D1 进度行 | 已实现 | 状态字右对齐成独立一列（`max-w-[40%]` 截断），行尾固定宽槽位：`›` / 绿勾（已完成）/ 橙色 ⓘ（只有用量限制）；颜色：Needs you `attention`、用量限制 `orange`、打断和失败 `red`。`data-task-slot`、`data-task-mark`、`data-running-agent` 和标题的 `font-semibold` 不变，新增 `data-task-status` |
| D2 Starting | 已实现 | 托盘行里 `not_started` 写 `assistant-tasks.status_starting`（Starting / 启动中 / 起動中）；`lib-state-labels.not_started` 不动（To-dos 页、任务板还用它） |
| D3 用量限制第二行 | 已实现 | 用量限制行的第二行是 `usageLimitLabel`（「Usage limit · resets 14:20」，已知重置时间时）；没有重置时间时是 `lib-usage-limit.short` / `resumes_later`。每 30 秒跟着宽限时间刷新。聊天里的用量限制卡本来就有 |
| P2 折叠行 | 已实现 | `AssistantActionBar` 的 `openRows`（不叫 `expanded`，那是整个托盘铺满，#4656）；`NeedsYouRow` 对计划、消息、有问题的 Agent / 任务、拍板、验收折叠成 `button[aria-expanded]`（标记、标题、在等什么、种类、chevron），展开后外层 `div[data-needs-row][data-needs-open]` 里是标题按钮（再点折叠）和原来的完整卡。`data-needs-row` 在两种状态下都在最外层。没有问题的 Agent、只是在等的任务、失败行本来就是一行，不变；对话自己的卡（`OwnAskRow`）不变。换托盘时全部折叠；答完的卡从 Needs you 消失，展开状态的键是「行键 @ 这一轮」，留在集合里直到换托盘：撤销「不处理」后行回来仍是展开的，同一个任务再问一次（新一轮）回到折叠。展开后卡里的任务标题不再是单独的「打开任务」按钮（标题行改成折叠开关） |
| P4 用词 | Web 无需改 | Web 本来就是 Later / Don't handle；本文 D9 / P4 已改正 |
| P5 `--danger-wash` | 已实现 | 新 token，失败 / 中断结论卡、待处理的中断批次卡、Needs you 里的失败行用；`--red-tint` 不动。对比度见 D10，`theme-contrast.test.ts` 钉住 |
| P6 px 字号棘轮 | 已实现 | `scripts/ci/web_font_ratchet.py` + `web_font_baseline.json`（3423 处，314 个文件）+ `test_web_font_ratchet.py`，接在 `guards.sh`；只能减不能增，`--update` 只降；拆分或搬动文件时，没有记录的新文件可以拿走别的文件在同一次改动里少掉的数（总数不会升） |
| P7 死代码 | Web 已删 | `TaskCard`、`useTaskCard`、`TaskLine`、`TaskSentList`、`useTaskUltracode`、`TaskTitle`、`useTaskMenu`、`taskCardDrawn`、`useTaskCardShown`、`FeedLineView` 的 `task` / `plan` 非简化分支，`receipt_failed_above` 等 6 个只有它们用的 i18n 键，和只测这些的用例。保留：`takenIn`（`lib/feed.ts`，隐藏交接消息的规则，原来是 `TaskCard` 列出它们；现在没有地方列，留待后续决定）、`ReceiptSummary`、`Clamped` |
| 文档 | 已改 | 本文 §0、D1–D5、D7、D9、D10、P1–P7、§4.1、§4.4、§6；`DESIGN_SYSTEM.md` 的 `--danger-wash` 行和 4.8.0；`docs/operations/testing.md` |

iOS 一侧：见 iOS 的 PR。说明：iOS 聊天里的交接卡一个条目一张（Web 是一个 Agent 一张，120 秒内合并），形态一致，这个差别可以接受。

没做的：`WaitingRow`（`Brief.tsx`）有同样的「打开」链接挤压，不在 P1 范围；`text-card-title` 等字号别名；展开后给「打开任务」留入口。
