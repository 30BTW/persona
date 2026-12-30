# Bringing Lark features in (#392)

For the current source inventory and the earlier gateway move, see [Lark integration](feishu.md#gateway-ownership).

Build on Persona's native Inbox, hub authentication, chat page, outbox and live sync, and bring missing features in one at a time; don't maintain two complete clients side by side.

## Entry point

**Messages** is now a **first-class surface** alongside **Assistant** and **Inbox**, configured from the vendor-neutral **Settings → Messages** page rather than inside any single connector. **Settings → Messages** holds **Show Messages on Home / in sidebar** (off by default), individual switches for every discovered `contributes.messaging` source, **Show AI assistants in Messages** (on by default), and **Show coding Agents in Messages** (off by default). Legacy **Settings → Connectors → Lark** keeps a shortcut link to **Settings → Messages** and migrates previously saved browser/device keys (`lark.homeMessages`, `lark.messagesAgents`, `lark.messagesCodingAgents` on web; `integrations.lark.*` on Apple) to the vendor-neutral `messages.*` keys.
When enabled, Messages sits at peer navigation level beside Assistant and Inbox on both Web (sidebar, collapsed rail, phone tab bar, narrow top switch) and Apple (iPhone top switch **Assistant / Agents / Messages**, regular-width iPad **Messages** tab, and Merged sidebar immediately after **Inbox**), even when no Lark extension is installed or `module.lark` is disabled. When off, navigation returns to its default uncluttered layout. The setting is stored locally per browser/device and survives restarts.
On the retired native Mac, the same switch added a **Messages** section above the Inbox in the sidebar: chat list on the left, chat on the right (#3162, [mac.md](../archive/apple/mac.md), "Main window").

On Android, the same device-local switch adds **Messages** to the shared Assistant sidebar rather than creating a third primary destination. It is visible while the selected hub provides native Lark chats; a real pairing's initial null repository is loading and preserves any process-restored route until DI publishes it. Demo mode has no repository and offers neither the switch nor the destination. The page keeps the original default-account, server-order direct / group chat browser with cursor pagination and opens the existing native `LarkScreen`; Back stays on the Messages host. Loading, empty and failed first reads differ, refresh is atomic over the loaded window, and refresh / tail failure retains rows. Disabling the switch forgets only Messages and its drill-downs without erasing the saved preference or changing other roots; the retained Assistant path is restored even while Agents is selected, without switching tabs. Account chips, the pinned shelf, All / Unread filters, deep search, a conversation-list disk cache and chat-body prefetch are not part of this Android slice. See `docs/android/android.md` "Optional Lark Messages on home (#511)".

- The Inbox keeps doing cross-source aggregation, AI triage, drafts and to-dos; the Lark filter keeps its original purpose.
- **Messages** browses all direct and group chats; tapping one reuses `LarkChatView`. Swiping right in a chat returns to the message list; the list and the neighboring home pages switch with a horizontal swipe.
- The top right of **Messages** opens the existing Lark settings. If the switch is turned off on that page, the settings stay open; closing the settings returns to **Assistant**.
- The list first shows a cache isolated by hub address and device credentials, then updates through the existing session API; live changes update the loaded page window, and the cache is replaced once a whole batch succeeds; a failed refresh keeps the existing list, and a successful one removes chats you've left.
  The list does not add every chat to background message prefetch; prefetch keeps the existing Inbox / recent chats policy.
- Search is explicitly limited to loaded chats. When not connected it goes back to the Lark settings; on network errors it keeps the cache and offers a retry.
- Quotes, thread replies, read state, media, time grouping and message alignment follow the mainline implementation.

## Personal Agents in Messages

The Messages page lists the personal Agents (`/api/v1/agents/sessions`: Grok Bot, Muse, Claude Duet and the other
sources' conversations) with the Lark chats, the latest message first, as Lark's own client lists its bots among the
chats. Each Agent row draws its own avatar (`/api/v1/agents/sessions/{id}/avatar`), its service's name beside the
title, its latest message (`previewText`; "Me:" before the user's own, `previewIsMine`), the time and its unread count.
Who it serves: everyday people who talk to both their colleagues and their AI assistants and want one place to read them.

- **Order without breaking source paging.** Each messaging source keeps its own cursor and ordering; each Agent goes before
  the first chat older than it (`rankTimeMs` against `updated_at`). While a source has a next page, an Agent older than the
  oldest chat loaded waits for that page, since a later page may hold newer chats and the Agent would jump up past them;
  an Agent without a time (`rankTimeMs <= 0`) is never put on top. With no next page, or while searching, every Agent that
  matches is shown. The rule is pure logic in both apps: web `web/src/views/messages/mixed-feed.ts`, iOS
  `apple/Persona/Views/Inbox/Lark/LarkAgentFeed.swift`.
- **Pinned.** An Agent pinned in the shared personal-Agent preferences (`pins`, `GET`/`PUT /api/v1/agents/prefs`) sits on
  the pinned shelf with the pinned chats, with its unread badge; the web pins and unpins it from the open conversation's
  title row, iOS from the row's context menu. On the web a pinned Agent leaves the list below; on iOS it stays in the
  list too, as pinned chats do there.
- **Filter and switch.** With multiple streams present the page shows All / per-source chips / AI assistants on the web (iOS adds source pills and AI Assistants
  beside All / Unread). **Settings › Messages › AI assistants in Messages** turns the mixing off for that browser or
  device (on by default; it changes nothing while there are no personal Agents).
- **Opening one.** The web opens it on the page's right side at `/messages/agent/<session id>` (two segments, so no Lark
  chat id is read as an Agent), in the Agents page's conversation view without its own title row
  (`AgentConversation` in `web/src/views/agents/AgentsView.tsx`); iOS pushes `PersonalAgentSessionView`.
- **Hub.** `previewText`, `previewIsMine` and `onTopRankTimeMs` are optional fields of a source's `sessions` answer
  (docs/extensions/extensions.md), passed through unchanged; `previewText` is also part of the list index's search text.
  Avatars that are `.ico` favicons are served as PNG (`server/internal/agents/avatar_ico.go`), like SVGs.

### Coding Agents in Messages (opt-in)

People who also work with coding Agents (Claude Code, Codex, Cursor, etc.) can opt in to mix active (non-archived,
top-level) coding Agents into the same Messages feed via **Settings › Messages › Show coding Agents in
Messages** (`web/src/lib/messages-prefs.ts` `messages.mixCodingAgents`; Apple `MessagesPreference.codingAgentsInMessages`,
migrating legacy `lark.messagesCodingAgents` / `integrations.lark.messagesCodingAgents`).
The switch is **off by default** on every client and stored locally per browser or device, so everyday Messages users
see no change unless they opt in.

- **Contact row and badge.** Each coding Agent renders as an individual contact using `CodingAgentAvatar` (model/vendor
  avatar + bottom-right `HostingEngineBadge` + top-right live `StatusMark` / `StatusDot`), reusing the shared Agents pin
  and mute state, unread/needs-you attention indicators, and search matching (title, directory, preview, model, agent,
  hosting engine, machine).
- **Order and filter.** Uses the same `interleave` and Feishu paging-boundary rules in `mixed-feed.ts` and
  `LarkAgentFeed.swift` so Feishu chats keep their gateway order and cursor. When enabled with at least one active
  coding Agent, the top filter bar adds a **Coding Agents** chip/pill.
- **In-tab opening.** Web opens a coding Agent in place at `/messages/coding/<machine id>/<session id>` (three segments,
  distinct from one-segment Lark chat IDs and two-segment `/messages/agent/<id>`) using a lazily loaded embedded
  `ChatView`; iOS pushes `ChatView(key:)` onto the Messages tab's `NavigationStack`.

## Later scope

### Pinned chats on the home page (#949 phase 1)

The top of the Messages page shows the Lark gateway's full set of pinned chats, with order and unread counts following the server. By default it's one row of avatars; when there are more than fit in a row, tap **Expand** or pull down and release to expand, and pulling down again doesn't refresh messages. Once the expanded area scrolls off the top it collapses automatically; scrolling back keeps it collapsed, without requiring a return to the very top of the page. Tapping an avatar uses the same chat page and back path. Pinned chats appear both in the avatar row and in the list below (as in the official Lark client): the hub's chat pagination puts pinned chats first, and the list puts them back where they belong by their latest message time; ones older than the last loaded chat, with more pages left, appear once that page is loaded. While searching, the avatar row is hidden and results include pinned chats as usual (the de-duplication in #1307 was a misunderstanding and has been corrected). Expand / collapse uses `Theme.Motion.expand` (0.4 s), slower than state changes so the eye can follow.

Pinned chats and the loaded chat pages form one snapshot, isolated by hub address, device credentials and the Lark account the server confirms. The cache is shown first and read silently in the background; on failure the last complete snapshot is kept. Switching accounts or signing out removes the old account's data immediately, and late responses can't be merged into the new account. Live replacements for the same account are deferred while dragging, then the latest snapshot is applied after it stops, keeping the reading position. New data does not trigger a whole-page refresh prompt.

This requires hub support for `account_bound=1`; when an old hub doesn't return account ownership, records without an owner are not stored in the new cache and the user is asked to update the hub. Reading the Lark gateway's actually selected account and checking it before and after the page read is not a database transaction spanning sign-in operations. Pins inside chats are phase 2 below; this phase does not include editing the pinned chats on the home page.

### Pinned messages in chats (#949 phase 2)

The Pin button at the top right of a chat opens a native list that pages automatically near the bottom. Tapping a pin first confirms the original message can be located, then closes the list and scrolls to and highlights it in the original chat; thread replies use the existing thread page. If the original message can't be found, it stays in the list and does not lose the chat's reading position. Closing the list doesn't change the reading position either.

Long-pressing a message that supports it offers **Pin**; it can be removed from the list. Both require confirmation. Permission comes from the capabilities of the current message from the Lark gateway; before writing, the hub checks again that the original message, chat, account and pin match. Recalled or deleted messages can't get a new pin; whether an existing pin can be removed is still up to the server's permissions. A timeout or lost receipt is not retried automatically; the list is reread first to confirm the result.

The list reuses the OLK external display, decrypted body and keep-recalled settings; when the original message is missing or not permitted, it keeps an understandable placeholder. The pin list lives only in the current page's memory, responses are `no-store`, and there is no separate plaintext cache on disk. Offline, an open list keeps the last complete data; a cold start offline cannot restore the pin list. Switching accounts or signing out clears the old content, and late responses can't refill it.

The Lark gateway's pin list GET **marks pins as read**. So it's only read after the user opens the list or explicitly acts on a pin, not prefetched on the home page, and automation never runs against a real account. Subscribe to `pins.updated` and ignore `pins.read-state.updated`, so reading the list doesn't trigger an event that reads the list again in a loop. An old hub / old Lark gateway each return a specific upgrade prompt; a missing original message is not misreported as an outdated version.

Locating a normal message uses an around window; thread replies use the Lark gateway's existing before cursor for at most 20 pages of 100 messages each, and beyond that it says clearly that the message can't be located for now. Checking the account before and after the read is not a transaction across upstream sign-in operations, so a very short account-switch race remains; don't describe this check as an atomic upstream write.

Verification: `LarkChatPinsTests`, `LarkChatPinFlowTests` and the Go pin API tests cover paging, account switching, OLK redaction, keeping data on failure, locating, and unknown write results; screenshots and execution boundaries are in Pin message verification.
### Automatic history paging (#1033)

In normal group chats and direct chats, scrolling up to within half a screen of the top of the loaded content automatically reads the next earlier page; there is no more tapping **Load Earlier Messages**. Only one request runs at a time, and the top shows a single small spinner. A failed read shows one tappable retry row and doesn't retry automatically; an empty page, a duplicate page or a cursor loop keeps what has been fetched and stops until tapped, so no request loop forms. When there are no earlier messages, nothing shows at the top. Topic groups keep the original manual button (#333's topic paging is unchanged).

After a page is prepended, the message being read stays at the same place on screen (to the pixel): when the page lands, the message in the middle of the screen is taken as the anchor, only that row reports its position in the content, and the list shifts by however much the content above it changes (`LarkHistoryHold`, the same approach as `ChatPin` in Agent chats). New messages arriving, finger drags and momentum scrolling work as usual meanwhile; when following the newest end (short chats), the original follow logic takes over. Keeping the scroll position by id and `defaultScrollAnchor(for: .sizeChanges)` were both tested and don't work; see `docs/lessons/ios.md`.

History requests carry the Lark account `account_id` that the current chat belongs to (with `ol_account` when there are several accounts); the extension that connects Lark checks that account before and after reading, and the response carries `account_id` and is `no-store`. If the response's account is wrong, or an old version returns no ownership, it is not merged, with the prompts "Your Lark account changed. Open the chat again." and "Update the hub to load earlier messages" respectively. Old versions only affect history; reading the latest messages is unchanged. Leaving the chat, going to the background, switching accounts or jumping to a pin's location cancels the request, and late responses are not written back.

Verification: `LarkHistoryPagingTests` (unit), `LarkHistoryFlowTests` (simulator + isolated mock `MOCK_LARK_HISTORY=1`, light / dark): position kept after prepending, retry on failure, stopping on duplicate / empty pages / cursor loops, stopping after a short page is auto-filled, no late responses landing after leaving or switching accounts, direct chats, flicking fast to the earliest, no movement when new messages arrive while reading, single line at large text sizes; tests for the account check and unchanged old calls live in the extension that connects Lark.

### Jump to latest (#1034)

Tapping **Jump to Latest** goes back immediately to the newest messages already on the device, without waiting for the network: when the window moves away from the newest end (opened at the unread position, jumped to @Me, located a pin), the newest 80 messages at that moment are remembered; if there are none, the chat's local cache is used, whichever of the two is newer. After reaching the bottom, it silently fetches the latest page once, with no spinner: if it connects to the local tail (the latest page starts right after the tail, overlaps it, or is all the messages), new messages are appended in order and de-duplicated; if there's a gap (many messages arrived while away) and you're still at the bottom, the latest page replaces what's there (scrolling up auto-pages as usual); if you've already scrolled up, the position you're reading is left alone and only a small progress indicator hangs at the bottom, and the gap is filled in order when you scroll to the bottom. Only when the device has no latest message at all does it wait for the hub, with the button showing loading. The button hides once you're truly at the bottom.

Verification: `LarkPagerTests` (keeping the tail page, taking the newer of the cache and the kept copy, connected / gap, filling in order after a gap), `LarkJumpLatestFlowTests` (simulator + the "跳转测试" (jump test) chat of `MOCK_LARK_HISTORY=1`, with a new chat id per test case so earlier caches don't interfere; holding back the latest page proves it doesn't depend on the network).

Sending images and files is tracked separately in #410 and extends the existing chat page. Contacts are on hold at the user's request.
Differences such as encrypted messages and cached scrolling are verified separately later, each in its own issue.
Claude / Codex, host connections and the terminal keep using the Persona architecture.

## Moving to a standalone extension

This is the plan for moving the built-in Lark module out into an extension of its own (#38391). The takeover is not
built. Today `server/extensions/lark` holds a candidate that says it is not enabled. It can trade the app's tokens for the
host ([token providers](lark-token-providers.md#the-lark-extension-as-a-provider)), read documents, chats and minutes
([the sync in the extension](#the-sync-in-the-extension)) and collect the Inbox
([the Inbox in the extension](#the-inbox-in-the-extension)), but no host asks it or gives it an account.
File owners and steps are in the [migration inventory](lark-migration-inventory.md).

### What is decided

- Lark becomes its own extension. It does not merge into larkx, which signs in to the web client with a different
  identity and credentials, or into feishu-bots.
- The lark-cli command gate stays on each computer. The extension never approves its own commands.
- Capabilities move one at a time: first the sync of documents, chats and minutes, then the Inbox, then the bot. Each has
  its own owner and its own switch. The owner approves every switch.
- Meetings get no new public interface and stay in the hub when the bot moves. Questions with buttons are separate work.
  Only the bot's switch waits for them.
- There is one writer at a time. What the extension needs to go on is copied into its own storage at the switch, because
  an extension cannot write the hub's tables. The hub's copy is frozen until a rollback.

### Where the candidate lives

It lives in `server/extensions/lark`, beside the rules it shares with the module. Merging a change under the top-level
`extensions/` publishes it to the marketplace, so nothing goes there before the switch.
`scripts/test/test_lark_candidate_unpublished.py` checks this.

The host does not register the candidate either, so it is not in the extension list and `personad lark` does not exist.
`TestLarkCandidateIsNotRegistered` holds this until the takeover.

### What registering it does

Recording registered its candidate early and switched off. Doing the same for `lark` has two effects. Both were seen by
registering it in a test of the extension manager.

| Effect | At the switch | If it fails |
| --- | --- | --- |
| **New install**: the extension list gains a switched-off **Lark** that the owner can turn on. | Ask the owner first. Register the candidate only in the release that contains the whole takeover, so the entry works when it appears. | Remove the registration. An entry nobody changed has no saved row, so nothing is left behind. The built-in never stopped. |
| **Another extension already installed as `lark`**: after the upgrade it is taken for an identity conflict and switched off. | Register with a module hold, as GitHub and Mail do. The installed extension then keeps its slot, settings and data, and keeps running. Lark stays on the built-in, and the owner is told why. The switch is offered only after they remove that extension. | Remove the registration. Startup marks the conflict in memory and does not rewrite the saved row, so the extension loads as before. Never suggest an uninstall that deletes its data. |

Before the switch, test the second row with a package installed before the upgrade, as
`TestStandardBuiltinKeepsPreexistingMarketInstall` does for GitHub and Mail.

An alternative is a general "candidate" mark in the host's registration: the program is known but not listed and does not
hold its ID. It would allow registering earlier, but it adds a mechanism to the core. This is not decided, and nothing
here depends on it.

### Who takes over each ID

The new extension's own ID is `lark`. A same-ID package from the official marketplace can then replace it and roll back
([Moving a built-in provider](extensions.md#moving-a-built-in-provider-to-the-official-marketplace)).

| ID | Held today by | At the switch | On rollback |
| --- | --- | --- | --- |
| Extension `lark` | Nobody in this repository. An owner may have installed another package under it. | Register it as described above. The switch is refused while another package holds the ID. | The slot returns to the built-in with the same settings. |
| Channel `feishu` | The hub. Extensions cannot take it. | The registry lets only the verified successor declare it (source rule below), on install, when a stored row loads and never for an attached program. The host calls it only while `lark.bot`'s saved owner is the extension. What its program sends counts as the owner generation that program was started under. The host puts it on the call (`owner_generation`), and what a message, a button or a typed answer saves is checked against the owner's row in the same transaction. Whatever is not saved in the database (a card's final answer, the channel's state, a visitor who is refused) is preceded by a short check of its own, so what a program from before a handover still says changes nothing. The row is never held while something else is waited for. A visitor's question is kept by its ids in the bot's settings (`guest_sources`, the built-in's own rules in `extmgr/botguard`) before it is acknowledged, and the words are kept nowhere. | The host serves it again. Conversations, bindings and `feishu-` message IDs never changed. |
| API prefix `lark` | The hub for `GET /api/v1/lark/raw/documents/read`, or larkx when it runs. larkx also holds the API contribution ID `lark`. | Do not claim it. The host keeps the document route and calls the active implementation. | Nothing to undo. |
| Connector `larkcli` | The hub. Extensions cannot take it. | Make it transferable, but only to the verified successor. The hub's connector leaves the registry first, and the Inbox source, mutes and archive names stay the same. | `restoreOwnConnector` puts the hub's connector back. |
| Connector `larksync` | The hub. Extensions cannot take it. | The registry lets only the verified successor declare it (source rule below); the connector is registered on the extension side only while `lark.sync`'s saved owner is the extension. | The hub's connector is restored when the extension side is stopped, disabled or removed; the copy back completes first ([Rolling back the sync](#rolling-back-the-sync)). |
| Connector `larkinbox` | Nobody. The candidate names it. | The host's `larkcli` connector stays and takes the extension's things under its own ID, so no item, mute or archive changes its name. | Nothing to undo. |
| Connector `feishu` | feishu-sidebar | Never claim it. | Nothing to undo. |
| Connector `lark` | A Lark gateway extension, when one is installed | Never claim it. | Nothing to undo. |

Adding `larkcli` and `larksync` to `MigratableConnectors` is not enough, because that list lets any extension take an ID.
It also changes how the Inbox reads the source (`isMigrated`), so check that path before the switch.

The reserved-claim rule is one generic registry callback, `HostClaim`, shared by host-managed tools and successor
contributions: the composition declares the successor extension, connector and channel, and the registry passes the package's
install source. Only a package compiled into Persona (`builtin`) or an official-market package whose signature was
verified at preview may claim a reserved connector. A same-id package installed from a local directory, upload,
remote socket, HTTPS download or a private market is refused in both preview and the install plan. The declaration
(`lark.sync` capability, extension id, connector id) is supplied by the Lark module through `botport`; the core does
not hard-code the ids.

Which side provides `larksync` is decided only by the saved owner in `capability_owners`, never by whether the plugin
process happens to be running. Before the handover the plugin may run to supply tokens while its `larksync` connector
is not registered and the hub's connector stays in place. `Successor.Start` yields the hub connector and registers the
plugin's; `Successor.Stop` removes the plugin's and restores the hub's. After a hub restart the extension is started
and its connector registered only when the saved owner is the extension. While the extension owns the sync, turning
it off restores the hub's connector: the built-in scheduler sees the extension owner and starts no run, so the frozen
tables are only readable and the knowledge base's position does not move backwards or duplicate. It cannot be uninstalled
then ([Keeping the extension](#keeping-the-extension-while-it-has-the-sync)).

### Old addresses

Released clients keep calling the addresses below, so they stay in the host. The host keeps sign-in checks, approvals and
send receipts, then calls whichever implementation is active. If that one is unavailable, it answers 503 and does not
fall back to the other.

- `/api/v1/bots/feishu` and everything under it, including `sync`
- `/api/v1/meetings/lark/…`
- `/api/v1/assistant/feishu/…`
- `/api/v1/settings/collab/lark`, which stays with round tables and does not move
- `GET /api/v1/lark/raw/documents/read`

Except for the document route, an extension cannot claim these through its `api` contribution: the hub and its manager
keep the routes they already serve.

### Installed beside larkx or feishu-sidebar

- **larkx**: both can run. An API contribution ID can have one owner, even while that extension is off, so a second `lark`
  would block one of the two installs. The prefix is not checked that way: with two claims, the extension whose ID sorts
  first answers, so `lark` would silently take larkx's requests. Not claiming either avoids both. While larkx runs, it
  serves `/api/v1/lark/…`, as it does today.
- **feishu-sidebar**: both can run. It keeps the connector `feishu`. The channel `feishu` is a different extension point
  and does not clash with it.
- **feishu-bots** and **feishu-doc-comments**: neither shares an ID with the new extension.

Two extensions may be signed in to the same chat. They have different identities and message records, so neither takes
over the other's messages.

### Data and credentials

| Data | Where it stays | Rule |
| --- | --- | --- |
| Bot app, owner pairing, sync bindings | Host settings, sealed | Pairing and bindings stay in the host. The app secret moves to the extension, which exchanges tokens for the host as a [token provider](lark-token-providers.md). The host then keeps no copy, so a rollback asks for the secret again. |
| Refresh tokens | `bots.feishu.sync.bindings` | Each refresh voids the old token, so a copy would sign the owner out. Only the host stores them and starts a refresh, under the binding's lock. The extension sees one during the call that exchanges it and never stores it. It keeps only the short-lived access token. |
| Sync cursors, index and outbox | The `lark_sync_*` tables, or the extension's `storage.records` while it has the sync | One run commits all three at once. The tables are frozen while the extension has the sync. |
| lark-cli login | Each computer | Not moved. The extension never reads the login files. |
| Chats, archive, Inbox items, mutes | Their current tables and names | Readable with either implementation, and with Lark switched off. |

### Switching writers

The host stores one owner per capability, `builtin` or `extension`, with a generation that grows by one at every change
(table `capability_owners`). A capability without a row belongs to the built-in. While an extension is the owner the row
also has its public ID (`extension_id`), written and cleared in the transaction that changes the owner. The ID means
nothing while the built-in is the owner: v0.28.0, which does not know the column, takes the sync back without clearing it.
An empty ID is refused by the code that writes it, not by a constraint, which would be new to a released table
([N-1 rules](../operations/n1-compatibility.md#1-migration-gap-rules)).

Only the sync, `lark.sync`, has an owner today. `HandOver` and `TakeBack` of the sync service change it
(`service_switch.go`). Nothing calls them, and they refuse unless the host has a verified successor, which it does not
have while the candidate is not registered.

Every write to the sync's tables names the owner and generation its run began under. The database compares them in the
same transaction and holds the row, so a change of owner waits for a commit under way, and a later one is refused. A run
from an earlier generation is refused even when the built-in has the sync again. While the extension has the sync, the
built-in starts no run and prunes nothing.

The steps below are for one capability. The others go on as they were.

1. Check the package, permissions, IDs and data version. Nothing has changed yet.
2. Stop taking this capability's new work: sync runs, Inbox reads, or bot messages and sends. Refuse the bot's switch
   while a meeting is live.
3. Let running work finish. Record each send as sent, failed or unknown. The sync's switch does not wait: it is refused
   while a run is under way.
4. Stop the old writer. For the bot, confirm its connection is closed.
5. Copy the saved state, compare the copy with its source, and save the new owner and the next generation. Refuse a copy
   that would not fit before anything is written.
6. Start the new writer paused. Once it proves its identity and reads the saved state, let it take new work.

A send with an unknown outcome is never sent again, by either writer. The new writer sees it as unknown and tells the
owner, who can check the chat and decide.

### When something fails

| Failure | Result |
| --- | --- |
| Before the new owner is saved in step 5 | The old writer resumes. Its data and the saved owner never changed. |
| Work does not finish in time at step 3 | The switch is cancelled and the old writer resumes. |
| The database does not confirm step 5 | Neither writer starts until the saved owner has been read back. |
| The new writer does not start or stops later | The capability shows as unavailable. The old writer does not start by itself. The owner can retry or roll back. |
| The owner rolls back | The same six steps in the other direction, with a new generation. The new writer loses its write access before anything is copied. |
| Lark is switched off or the package is removed | No writer runs. History stays readable and the data is kept. |

Rolling back works only while the built-in is still in the release and can read the data. Until the built-in is deleted,
the extension must not write a format that the built-in cannot read.

### The sync in the extension

Code: `server/extensions/lark/syncjob`, `syncstore` and, shared with the built-in, `syncread` and `syncrun`.

- **Accounts come from the host.** It writes one record per account into the extension's collection `accounts`: whose
  content to read, the tier, the hour of the daily run and when the owner authorized. The records hold no token and no
  secret. The extension only reads them, and looks every 5 minutes. Without one it does nothing. How the runs went is in
  `runs`, which only the extension writes, in the form the binding's settings use.
- **The same run and the same rules.** Reading, repairs, health, retries and the time of the next run are the built-in's
  code, so an account goes on where the other side stopped.
- **Tokens.** A run starts only with an access token the host's last refresh left. One the platform refuses is dropped. The
  account then waits for the host's next refresh, which also finds out whether the owner has to authorize again.
- **Chats** are fetched by the knowledge base through the connector `larksync`. Its position is the outbox sequence.
- **Documents** are pushed with `connector.items.put`, at most 100 or about 16 MiB at a time. The position moves after the
  acknowledgment. A batch whose answer was lost goes again, and the knowledge base skips what it has.
- **Limits.** A cursor or document over the 96 KiB of one record is stored in parts. A run over one commit (32,768
  operations or 64 MiB) is written ahead to a journal nobody reads, and counts from the commit that completes it.
- **U+0000** is removed before writing, as the hub's tables do, because the copy back could not store it.
- **Permissions.** Besides its own storage it needs `kb.read`, to find documents that other sources know only by link. That
  listing leaves out sensitive entries, which the built-in would also fetch.

### Rolling back the sync

The built-in must not go on from its frozen tables. The knowledge base keeps its own position in the outbox, by sequence
number, and that position moved on with the extension. New rows numbered below it are taken as read, so their messages
never arrive. In a test 1542 messages were lost this way.

The extension's process is stopped and its write access withdrawn first. The host binds the storage to a run of its own,
so a process that is still about cannot store anything. How the accounts' runs went is saved to the bindings. Then the
cursors, the index, the outbox, its sequence and the owner are restored in one transaction, which compares the new tables
with their source before it ends. The sequence goes on after the extension's last one, which is never behind the
knowledge base's position. If the transaction does not complete, the sync stays with the extension, which is started again
because it trades the app's tokens. It may have no accounts by then and read nothing. The owner can try again or let the
extension go on. No account has to be authorized again.

The way back needs the extension switched on. While it is off the request is refused, the owner stays the extension and
neither side reads.

### Keeping the extension while it has the sync

Only the extension's storage holds what the way back copies. So the registry asks the host before an extension leaves
(`Registry.MayRemove`), and the rule in `extmgr/syncsucc` refuses for the extension that the saved owner names. It compares
public IDs and asks for nothing else, so it holds in builds without the Lark module, which have no declaration of a
successor. The refusal says to give the sync back first. Nothing is given back by itself.

When the owner cannot be read, or the record says an extension without naming it, no extension can be uninstalled until it
can. The grants of the installed version prove nothing: an upgrade or a rollback can drop `storage.records` and leave the
records behind.

**Do not register the candidate before there is a proper way for the owner to give the sync back.** Without one an owner
who switched could neither uninstall the extension nor get the sync back.

| What could take the extension away | What happens while it has the sync |
| --- | --- |
| Uninstalling it, keeping or dropping its data: from the app, the command line, the admin UI, with its pack or as a retried operation | Refused. All of them end in `Registry.Uninstall`. A pack's other members may go, and the answer names the one that stayed. |
| An upgrade that gives it another ID (`replaces` in the market) | Refused. The owner record and the declaration name the old ID, so the way back would not find the extension and the uninstall rule would no longer apply. |
| A rollback that gives it its earlier ID back | Refused, for the same reason. |
| Rolling back to the version compiled into Persona, or to an earlier package of the same ID | Allowed. The row, its storage and the saved owner stay, and so does the rule. |
| Upgrading to another package of the same ID | Allowed, with the same result. A package that may not use the record storage or does not declare the connector cannot sync or be taken back from until a proper version is installed again. |
| Removing kept data of an earlier installation | Allowed. It never touches the storage of the present one, and is refused while a row of that ID exists. |
| The market no longer lists it | Nothing. No code removes an installed extension because of the catalog. |
| A Persona build without the compiled version, or a switched off module | It is not listed or run. Its row and its storage stay. |

A switch and an uninstall at the same moment are not serialized with each other. What starts the switch in a release has
to hold the manager's package lock (`packageMu`), as installs and uninstalls do.

### Switching the sync

- **Refused before anything is written:** without a verified successor; while the host still has the App Secret; while an
  account in use reads through a sync app of its own, whose secret the extension does not have; while a run is under way;
  when the copy would not leave 128 MiB of the extension's 1 GiB free; or when the token source cannot exchange a fresh
  tenant token and read bot info again immediately before the copy. That last check uses the same call as choosing the
  extension as the token source and changes nothing; `attend` and `TakeBack` do not repeat it. On any failure before the
  owner row is saved, the built-in sync continues unchanged.
- **The copy is whole:** all cursors, the index and the outbox with their sequences and times. Documents older than a week
  are not offered to the knowledge base again, as the built-in does not either.
- **It is compared twice:** the extension's records with what was read, and the tables once more in the transaction that
  saves the owner, when nothing can write them any more. A run that another process stored in between refuses the switch.
- **After the owner is saved** the extension gets its accounts, and only then reads. Until that succeeded neither side
  runs. Asking for the switch again goes on from there, and asking for the way back works too.
- **While the extension has the sync** the host refreshes the tokens, passes on what the owner changes on the accounts,
  takes over how the runs went for the page and the notices, and sends `lark.messages` for what the extension stored. "Sync
  now" does nothing then, and an account added through a sync app of its own is not read until the way back. After a restart
  of the host the messages stored just before it may go untold, as with a run of the built-in. The host reaches the extension's storage beside the running process, not through its program.

The host-side `Successor` is wired behind the module port: it starts and stops the verified program through the normal
runtime and `specOf` sandbox, binds its storage to a process or host run, and moves the connector `larksync` between the
two. The extension candidate itself is still not registered in a production build (`TestLarkCandidateIsNotRegistered`
and `test_lark_candidate_unpublished.py` stay as they are), so until registration ships `SyncSuccessor` returns "no
verified extension can take it over". The owner transaction and the source/connector rule live in `db/lark_sync_switch.go`,
`internal/extension` and `internal/extmgr/syncsucc`; the later inbox and bot handovers reuse the same owner and verified-
source rule rather than a second implementation.

### The Inbox in the extension

Code: `server/extensions/lark/inboxjob` and, shared with the built-in connector, `inboxread` and the reads in `larkcli`.

- **The same rules.** Both sides run `inboxread.Collector`: the search window, seen IDs, topics, grouping, item threads,
  comment revisions, visibility and limits exist once. Each side brings its own runner and store. Sign-in, sending, recall
  and the check of a reply's chat stay in the host.
- **The host decides.** It writes one record, `config`, into the extension's collection `inbox`: the path of lark-cli, the
  profile, which source has the Inbox, the visibility controls and the connector's options. Nothing writes it yet. Without
  it the extension runs no command and stores nothing.
- **Changed settings.** The config's revision is checked before every command, in every commit and at the end of a round.
  Once it changed or is gone, the round stops, saves nothing, and what was handed over before is withdrawn at once. New
  settings make a new collector. As after a restart, it reads the open comments again and hands them over under the same
  IDs.
- **Named chats.** A search of one chat answers with its messages. Both sides therefore settle whether the chat may be
  read before they search it, for an exact replay and for the owner's promises. While direct chats are left out, the
  chat's own record has to say that it is a group.
- **Accounts.** What is kept belongs to one sign-in: the cloud, its app and the user (`inboxjob.Account`). A round asks who
  is signed in when it starts and before each commit. Another account gets a collector and records of its own, and finds
  nothing of the one before.
- **Storage.** The things and the progress are the built-in's two settings as JSON, in the records `things/<account>` and
  `progress/<account>`, cut into parts. The things are written first. A process that ends between the two reads the
  messages again and makes the same items. Comment progress is in memory only, as in the built-in.
- **Handing over.** The extension polls in its own loop and tells the host when something changed. `inbox.collect` answers
  from memory.
- **The sign-in.** The extension runs the lark-cli on this computer under the profile the host names, with the sign-in that
  is already there. A sandbox that hides lark-cli or its files makes the read fail. It is not worked around: no credential
  is copied and the host does not read for the extension.
- **Tags in message text.** The host escapes its own context tags in what the built-in collects. The extension does not know
  those tags, so the host has to escape them when it takes the extension's items.
- **Known chats.** The built-in uses its collected threads to name a chat and to find a message's chat only while it
  collects. Otherwise it looks both up in Lark.

`TestInboxReadParityRapid` runs the built-in connector and the extension's job over the same made-up account and compares
their reads, items and saved progress.

### Order of work

Steps 1 to 4 are done once for each capability, in the order sync, Inbox, bot.

1. Finish the steps in the inventory that the capability needs. The bot also needs an equivalent for questions with
   buttons.
2. Build its handling of IDs, old addresses and its owner. Test the switch and the rollback on a copy of realistic data.
3. Ask the owner. Before the first switch, this includes registering the candidate, switched off, and publishing the
   package.
4. Switch, and keep the built-in for the rollback period.
5. When every capability has moved, delete the module, its registration and the saved owners. The IDs and the data stay.

## Verification

- `LarkConversationsTests`: cache first, page window refresh, unread updates on the tail page and removal of chats you've left, concurrent refresh and load-more, page de-duplication and stopping on a repeated cursor, keeping the list offline and on cancel, credential isolation.
- `DemoHubTests`: demo-mode chats decode with the real model and can read chat history.
- `LarkEntryTests`: switch on → Messages on home → chat → swipe right to go back; swiping from Agents to Messages; opening settings from the Messages page and turning the switch off; switch state kept across restarts; two pages kept by default.
- `LarkMessagesShellTests`: swiping across three pages, cancelled gestures, overscroll on the last page and removing the third page.
- iPhone 18 Pro simulator, light and dark; screenshots. All with mock data; no test messages were sent to real accounts.
### Re-verifying against the mainline shell (2026-11-03)

Adapted to mainline `a2e28039`'s single page state in `ShellState`, synchronized routing, lazy creation and top bar animation guards; the three-page switch reuses these mechanisms, and the Mac doesn't get the iOS-only tab. The combined build passed 699 unit tests; then 15 targeted shell and encrypted-display tests passed. On iPhone 18 Pro, three entry-flow runs each passed in light Glass and dark BeautifulUI, and eight screenshots were updated and checked. iOS (including Watch / extensions) and Mac arm64 builds passed with Xcode 26.0.

The GitHub Actions smoke run was blocked by an account billing / quota limit and is not counted as passing; the results above are local. New review items in the attachments and persistence PRs are handled separately and are not claimed as done in this PR.

## Message Tweaks display (#882)

The entry point is **Settings → Connectors → Lark → Message Tweaks**; no new home page is added. Keep-recalled-messages and edit history share the Lark gateway's settings for the current account; the hub returns only these two booleans and the actually signed-in user ID, and doesn't forward script, stand-in or auto-send settings.

- Keep recalled messages shows the original content the Lark gateway kept, while keeping the **Recalled** label. It can't be restored when nothing was kept or only a system notice exists. The recall flag still drives permission checks; showing the original doesn't re-enable replies or reactions.
- Edit history offers the **Edited** entry only when enabled, and shows the versions that were kept. Encrypted content in the body, quotes, forwards and versions keeps using the OLK projection; when locked, only the public external display is shown. iOS's version cache strips decrypted bodies just like messages / quotes do; old caches are also cleaned of OLK bodies and forward previews before being read.
- The switches are held by the model for each hub connection, and responses are bound to the actual account; writes carry the account and the old value. Conflicts and unknown results are not retried automatically; after rereading, the user decides. When the settings can't be confirmed, kept content / the edit entry are hidden; a cold start offline doesn't borrow the switches of another account or the last connection either.
- The `local.settings.updated` event triggers a reread; when the hub merges a batch of messages it keeps a separate `settings_changed`, so settings changes don't depend on an empty chat list. Entering a chat, returning to the foreground and foreground polling also read the settings, for compatibility with old deployments that don't push this event.
- The Lark gateway needs to support `PATCH /agent/v1/settings/local/message-display` (upstream #987). Old deployments can still read the existing switches; changing them explains that an upgrade is needed.

These two switches only control display, matching the web semantics; they don't control retention or access authorization. After turning them off, the server doesn't delete kept content; clients with permission to read messages still receive recalled originals and history versions, and ordinary unencrypted versions may still be saved in the phone's cache. OLK decrypted bodies separately follow the never-written-to-disk rule.

The Inbox's AI triage and the assistant's quoting don't yet have a unified policy for recalled content, and may still put recalled `Text` into context; this is handled separately as follow-up to #882, and this display switch must not be described as AI access control.

Migration list:

| Feature | Current plan |
| --- | --- |
| Keep recalled messages, edit history | This phase, #882 |
| Encrypted body, external display, key distribution prompts | #764 merged |
| Unlock on phone, encrypted sending | #689 migrated; protocol in [encrypted messages](lark-encryption.md) |
| Disable read receipts | Later; must cover both chats and threads, and an old web switch must not be passed off as supported on the phone |
| Auto-recall, auto-signature, stand-in | Stay under the Lark gateway's existing server-side control; must not be turned on automatically by the migration |
| Watermark, Moments anti-deletion, desktop floating window, decorative counters | Web features; not copied as phone messaging features |

The associated PR records simulator flows for keep-recalled-messages and edit history; development screenshots are not stored in this tree.
