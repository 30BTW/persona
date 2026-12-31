# Feishu Multi-Bot (`feishu-bots`)

Publish and manage multiple independent Feishu / Lark custom-app bots inside a single Persona installation without routing their conversations into Persona's main chat.

## Features

1. **One-Click Feishu Device-Code App Registration & Auto-Configuration**: Create, configure, publish, and connect new Feishu/Lark bot apps directly from the extension page or via MCP tools (`feishubots_register_start` / `feishubots_register_status`) without manually creating apps or copying `app_secret` from the developer console. Supports `feishu`/`lark` dual-region auto-correction, opt-in unmentioned group message + bot-message scope triples, optional VC meeting scopes, encrypted restart-resilient registration state, best-effort Open Platform `AutoConfigure` (WebSocket events, card callbacks, publish), and backward-compatible manual credential entry under Advanced settings.
2. **Multiple Independent Feishu Bots**: Add any number of Feishu/Lark Open Platform bot apps (`app_id` + `app_secret`), each running its own persistent WebSocket long connection (no public IP required).
2. **Per-Bot Dedicated System Prompt & Non-Main Isolation**: Every bot has its own `system_prompt`, optional Persona `space`, `launcher`, and `machine_id`. Conversations always open with `main: false` under `per_thread` (default), `per_chat`, or `new_each` routing so they never pollute the owner's main chat.
3. **Passive & Semi-Proactive Group Engine (Inspired by `self-agent`)**:
   - **L1 `shadow`**: Silent background investigation on unmentioned group messages (with anti-chatter filtering and cooldowns), caching structured briefs for 3-layer recall (exact quoted/root message, same thread, recent chat window) when someone later `@`-mentions the bot.
   - **L2 `confirm`**: Silent background investigation followed by an owner DM confirmation card (`Send to group` / `Dismiss`).
   - **L2.5 `triage`**: Silent triage with `NO_REPLY` zero-trace suppression when no intervention is needed; posts clean cards directly into the main group stream (or thread in topic groups) when actionable findings exist.
   - **L3 `reply`**: Direct auto-reply on matched regex rules.
   - **Wildcard Dynamic Groups (`chat_id: "*"`)**: Match dynamic oncall/incident groups by `chat_name_pattern`, `chat_desc_pattern`, and `chat_exclude_pattern` (e.g. `[solved]`), with `trigger_on_join` via `im.chat.member.bot.added_v1` plus incremental chat-list polling (seeding existing chats on first boot so old groups are never replayed).
   - **Non-Owner Permit Flow**: Choose `owner_only`, `ask_owner` (sends an interactive DM approval card with Once / Always User / Always Chat / Deny), or `allow_all`, paired with outbound secret and local-path redaction.
4. **Automatic Feishu VC Meeting Attendance, Official `tp=vc` Launcher Link, Optional Calendar OAuth & Wake-Triggered Read-Only In-Meeting Q&A**:
   - Configure plugin-wide default meeting auto-join / accept-invites / title & exclude keywords (`PluginSettings`) inherited by newly created bots, opt into auto-join directly during one-click or manual bot creation (`feishubots_register_start` / `feishubots_upsert_bot` / UI), see auto-join badges in the sidebar and per-bot status bar, and toggle per-bot auto-join with one click (`toggle_meeting_auto_join`, which also enables `accept_invites` when turning auto-join on).
   - **Enterprise-Safe Meeting Registration & Official `tp=vc` Launcher**: Default one-click app registration and `AutoConfigure` with `EnableMeeting: true` request only VC tenant scopes (`vc:meeting.*`) and omit `calendar:calendar:readonly` unless `EnableCalendar: true` is explicitly opted in, preventing enterprise security policies that block calendar scopes from rejecting the entire registration page. Each bound bot surfaces the official `tp=vc` meeting launcher URL (`https://open.larkoffice.com/page/launcher?clientID=<app_id>&tp=vc` for Feishu, `https://open.larksuite.com/page/launcher?clientID=<app_id>&tp=vc` for Lark) in the bot overview, meeting configuration section, registration completion card, and `feishubots_list` (`meeting_status.meeting_launcher_url`).
   - **Optional One-Click Feishu Calendar User OAuth (RFC 8628 Device Flow + Auto-Refresh)**: For tenants that allow calendar scopes, authorize each bot's Feishu calendar directly inside its tab (`start_calendar_auth`) with automatic `refresh_token` rotation before expiry; `CalendarUserToken`, `CalendarRefreshToken`, and pending `DeviceCode` are sealed at rest via the host `KeyRing` (AES-256-GCM) and stripped from all UI/MCP outputs. Manual `calendar_user_token` entry remains available as a fallback; tenants that restrict calendar scopes can enable `tp=vc` plus `accept_invites` and invite the bot into meetings directly or join by meeting number.
   - Includes single-bot-per-meeting arbitration (preventing Feishu's `121007` conflict), real-time `vc.bot.meeting_activity_v1` ingestion with deduplicated 5-second polling fallback, and automatic post-meeting summary delivery.
   - **Restart-Resilient Transcript Persistence, Active Session Recovery & Polling Observability**: Live captions and in-meeting chat lines are immediately appended to bounded `0600` JSONL files under `<dataDir>/meetings/<record_id>.jsonl` (`0700` directory, strict record ID validation, automatically cleaned up when meeting history rotates past 100 records) alongside persisted `PollPageToken` and throttled `LinesCount` updates. On restart, `RecoverActiveMeetings` reloads persisted transcripts and deduplication state, resumes polling for active meetings still within the 24-hour cap, and converges expired or unavailable-bot records cleanly to `ended` (with best-effort summary recovery). Polling and finalization failures are never swallowed: rate-limited logs and `MeetingRecord.Error` surface actionable diagnostics (including explicit `vc:meeting.meetingevent:read` and event subscription guidance for permission errors such as `99991672`) and clear automatically once polling recovers.
   - **Read-Only Transcript MCP Tool (`feishubots_meeting_transcript`)**: Inspect persisted captions, chat entries, metadata, summary, and error status for any meeting by record ID (`mt_...`), Feishu `meeting_id`, or 9-digit `meeting_no` (defaulting to the latest meeting), with `tail` (default `true`) or `offset`/`limit` pagination. Meeting status, transcript line count, summary state, and redacted error hints are also displayed in the extension UI.
   - **External HTTP Auto-Join Trigger (`POST /meetings/auto-join`)**: Enables `runtime.http: true` so authorized automation or other Persona extensions (with `extensions.call:feishu-bots`) can trigger rule-based meeting auto-join through Persona Hub forwarding at `POST /api/v1/extensions/feishu-bots/meetings/auto-join`.
     - Caller authentication requires Hub-injected `X-Persona-Role: full` or `X-Persona-Role: extension` (missing or other roles receive `403`).
     - Accepts a strict JSON body (max 64 KiB, unknown fields rejected):
       ```json
       {
         "meeting_no": "258206453",
         "topic": "Weekly Architecture Review",
         "event_key": "optional-idempotency-key",
         "bot_id": "optional-bot-id",
         "password": "optional-password"
       }
       ```
     - Evaluates enabled bots with `meeting.auto_join: true` against title include/exclude keywords (`MatchesTitle`), enforces single-bot-per-meeting arbitration (stopping on Feishu `121007` conflicts), and deduplicates by bounded, restart-resilient `event_key` (recorded only after a successful join or when this extension already holds the meeting).
   - **Opt-In Wake-Triggered In-Meeting Q&A (`meeting_qa_enabled`, default `false`)**: Strictly never interrupts ordinary captions or unrelated chat. Triggers only when an in-meeting chat message explicitly `@`-mentions/addresses the bot or matches `meeting_wake_keywords` (falling back to bot name/app name when empty), or when a live caption explicitly matches `meeting_wake_keywords`. Enforces multi-layer self-echo suppression, push+poll deduplication, per-meeting cooldown (`meeting_qa_cooldown_sec`, default `10`s), and single in-flight turn serialization.
   - **Per-Meeting Isolated Read-Only Conversation**: Binds at most one dedicated non-main Persona conversation (`main: false`) per `meeting_id` (never shared across meetings and never entering the main chat), optionally configured via `meeting_space`, `meeting_launcher`, `meeting_model`, and `meeting_effort`. Sends a bounded rolling transcript window on the first question and only incremental transcript updates on follow-up questions, runs in Persona's read-only permission mode (`plan`) plus strict read-only system-prompt guardrails, and posts concise, plain-text, outbound-redacted replies back to the meeting chat via `BotMeetingMessage`.
5. **One Physical Placeholder Bot + N Logical Role Agents (Meeting Event Bus & Unified Egress Arbiter)**:
   - **Single Physical Lease, Multiple Logical Roles**: A Feishu meeting is still held by exactly one physical placeholder bot with one active lease and monotonic generation (avoiding Feishu's single-bot-per-meeting `121007` limit). Logical role agents (for example minutes, technical review, or action tracking) register on the same meeting through `RegisterRoleAgent(token, RoleSpec, MeetingRoleAgent)` and receive generation-fenced, non-terminal-filtered inbound events (captions, transcript, participant/share lifecycle, in-meeting messages, and manual controls) through the meeting event bus.
   - **Isolation and Fanout**: Each role has its own bounded queue and worker goroutine with event-type and wake-keyword filtering. A slow, blocked, or failing role never blocks the physical meeting poll/leave loop or other roles; overflow drops are counted per role and in `MeetingBusStats(token)`.
   - **Unified Egress Arbiter**: Every logical role message/card/summary is submitted through `SubmitEgress(EgressRequest)` and sent only by the physical placeholder bot's single egress arbiter. The arbiter enforces (a) current lease generation and terminal-state fencing (stale generations and finalized meetings fail closed with `ErrStaleEgressLease` / `ErrTerminalEgress`), (b) idempotency-key deduplication, per-role and global send throttling, priority ordering, and single-send serialization, (c) role signature prefixes and full-chain echo fingerprint registration for both signed and raw text so any physical-bot receipt never re-triggers any logical role (cross-role `NoEchoLoop`), and (d) single authoritative finalization: queued unsent role speech is canceled at meeting end and at most one summary is sent (a role summary sent before terminal owns that single slot).
   - **Zero-Configuration Backward Compatibility**: `meeting.roles` is empty by default, so existing single-bot meeting behavior, greeting, wake-triggered Q&A, echo suppression, and summary delivery are unchanged. Roles can be declared in bot configuration (or attached at runtime) with:
     ```json
     {
       "meeting": {
         "egress_interval_ms": 250,
         "roles": [
           {
             "id": "minutes",
             "display_name": "Minutes",
             "signature_prefix": "[Minutes] ",
             "event_types": ["caption", "transcript", "message", "manual_control"],
             "wake_keywords": ["minutes"],
             "priority": 2,
             "min_interval_ms": 1000,
             "queue_size": 64
           }
         ]
       }
     }
     ```
     Supported event types are `caption`, `transcript`, `participant`, `share`, `message`, `manual_control`, and `*`. Manual controls injected with `PublishManualControl(token, action, detail)` are non-terminal and never end the meeting. A configured `egress_interval_ms` overrides the default 250 ms global egress interval; 0 or unset falls back to 250 ms. Idempotency keys are scoped per role and retained in a bounded registry (512 entries / 30 minute TTL), and job/terminal-lease registries are bounded the same way so long meetings cannot grow memory without limit.

## Open Platform Permissions

- Messaging & cards: `im:message`, `im:message:send_as_bot`, `im:message.p2p_msg:readonly`, `im:message.group_at_msg:readonly` (or `im:message.group_msg` for unmentioned proactive rules), `im:chat:readonly`.
- Events (long connection): `im.message.receive_v1`, `im.chat.member.bot.added_v1`, `card.action.trigger`.
- Meetings (optional): tenant scopes `vc:meeting.bot.join:write`, `vc:meeting.meetingevent:read`, `vc:meeting:readonly`, `vc:meeting.bot.realtime:write`, `vc:meeting.message:write`, events `vc.bot.meeting_invited_v1`, `vc.bot.meeting_ended_v1`, and `vc.bot.meeting_activity_v1`, plus the official `tp=vc` launcher entry (`https://open.larkoffice.com/page/launcher?clientID=<app_id>&tp=vc` / `https://open.larksuite.com/page/launcher?clientID=<app_id>&tp=vc`). Calendar auto-scan is optional (only for tenants that allow calendar scopes) and uses user scope `calendar:calendar:readonly` (with `offline_access` during device OAuth, falling back to `calendar:calendar:read` + `calendar:calendar.event:read`); default meeting registration does not request calendar scopes unless `EnableCalendar` is explicitly enabled.
