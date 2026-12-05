# Question reads

This part of PersonaWire is for the Apple chat integration in [#23394](https://github.com/nwverse/persona/issues/23394). The Hub routes and the [approved cross-client behavior](https://github.com/nwverse/persona/issues/18592#issuecomment-7299143273) define the contract. See [Question reads](../../../docs/protocol/protocol.md#question-reads-13021) and the Web implementation in `web/src/lib/question-reads.ts` and `web/src/views/chat/useQuestionMarks.ts`.

## PR 2 integration

1. Keep one `QuestionReadsReporter` in the chat lifecycle owner per paired Hub. Keep it across conversation openings so pending IDs can retry on reopen. Drop it when the pairing changes. Adapt the existing authenticated `APIClient` for that Hub with `QuestionReadsClient`:

   ```swift
   let client = QuestionReadsClient { request in
       do {
           return try await api.request(request.method.rawValue, request.percentEncodedPath, body: request.body)
       } catch let error as APIError {
           throw QuestionReadsClient.HTTPFailure(status: error.status)
       }
   }
   ```

   Pass the path through as already escaped. Use the same session routing and credential handling as the existing transcript requests.

2. When the selected conversation opens, create a fresh `QuestionReadsReporter.Conversation(session:)` using the transcript's `AgentRef`. Call `open(_:isActive:)`, forward changes with `setActive(_:for:)`, and call `close(_:)` on exit. Send lifecycle and read events from the same ordered chat coordinator, and carry the captured `Conversation` with callbacks or jump work. The foreground gate is chat shown **and** `scenePhase == .active`. A newly active opening starts GET, and a later activation resumes queued work. A request already on the wire can finish after leaving the chat.

3. Start with the lazy list's existing drawn targets and clipped viewport (`ChatView`'s `scratch.drawnLines` and `scratch.listFrame`). Treat target IDs as candidates. For answers split into lazy parts, resolve the owning exchange and measure against its full bounds in the viewport's coordinate space. Avoid any fixed row-percentage prefilter that can exclude an exchange already covering half the viewport. Apply `QuestionReadVisibility.countsAsRead(.visible(answer:viewport:), isActive:)` to the completed exchanges and coalesce newly qualified IDs into one `markRead(_:in:)` per observation. Re-evaluate visible candidates on foreground return and when their available bounds change. Use the owning user input's transcript entry ID, dropping the `#n` part suffix. Keep tracking outside row bodies, with no per-row geometry readers, full-history scans, polling, or observable scroll state added for receipts.

4. When a user-initiated jump resolves to a completed answer in the current conversation, evaluate `.jump` and record that answer's input ID at the jump action. The `jumpToInput` branch that resolves a line before `jumpToLine` is one such hook. It works before visibility samples or animation completion. Exclude queued and running exchanges and automatic scrolls from the jump hook.

`markRead` retains IDs before any network result. `snapshot(for:)` exposes the in-memory IDs, the optional `since` cutoff, and the local-only state for a chat that needs them. As on Web, completed answers that ended before a known `since` already count as read. Unsent marks survive a later mark, activation, or reopen within the reporter's lifetime. After a 404 or 405 that session keeps local marks for the same lifetime. The existing session-level `/seen` flow continues independently.

The reporter starts no work until a lifecycle or read event arrives. In PR 2, verify that reading on iOS clears the corresponding Web marks, and measure scroll behavior when wiring the existing list callbacks.
