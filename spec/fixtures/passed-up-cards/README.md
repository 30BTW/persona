# Cards passed up to the user from another conversation

A card raised in a Persona conversation (a direction's lead, a side chat) goes to its reviewer first. When the reviewer
passes it up with `ask_escalate`, it becomes the user's, but it keeps the session that asked it. These cases pin where
the Assistant's **Needs you** lists it, so the web and Android agree: in Main chat, where the user works, and still in
the conversation that asked. The Agents tab never lists it (`spec/fixtures/needs-you`,
`persona_conversations_are_not_agents`), and the hub counts it in `persona_cards` (`spec/fixtures/persona-cards`).

- A card is passed up when `delegating` is absent and `delegate` carries words (`reason`, `recommend`, …). A question
  asked of the user directly in that conversation has no `delegate` and stays there.
- A card whose asking session is muted, by itself or with its space, or hidden, by an Agent-folder rule
  (`hidden_by_directory`) or by hand (`session_hidden`), is not in Main chat, as `persona_cards` leaves it out
  (`docs/protocol/counts.md`). The session that asked decides, never the one it folds under. The asking conversation
  keeps its card.
- `input`: `main` and `lead` name two conversations, `manager` the assistant they belong to (the default one), and
  `sessions` and `interactions` are the hub's wire objects. `mutes`, absent for none, is the hub's too: muted
  `sessions` and `spaces` (`machine/name`), and in `allowed` the sessions turned back on inside a muted space.
- `expected.main` and `expected.lead` are the ids of the authoritative cards each conversation's Needs you lists as its
  own. Android replays both lists in order. The web replays `main` alone, in any order: it docks its own cards first.
  A display copy (`mirror_of`) stands for its original. Cards drawn inside a task's or an Agent's row are
  `spec/fixtures/entries`' concern.
- All data is made up.
- Run: `cd web && npx vitest run src/lib/main-chat-cards.test.ts` and
  `cd android && ./gradlew :core:domain:test --tests '*PassedUpCardsFixtureTest*'`. Apple and HarmonyOS do not replay
  these cases yet.
