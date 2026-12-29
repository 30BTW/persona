# Cards passed up to the user from another conversation

A card raised in a Persona conversation (a direction's lead, a side chat) goes to its reviewer first. When the reviewer
passes it up with `ask_escalate`, it becomes the user's, but it keeps the session that asked it. These cases pin where
the Assistant's **Needs you** lists it, so the web and Android agree: in Main chat, where the user works, and still in
the conversation that asked. The Agents tab never lists it (`spec/fixtures/needs-you`,
`persona_conversations_are_not_agents`), and the hub counts it in `persona_cards` (`spec/fixtures/persona-cards`).

- A card is passed up when `delegating` is absent and `delegate` carries words (`reason`, `recommend`, …). A question
  asked of the user directly in that conversation has no `delegate` and stays there.
- `input`: `main` and `lead` name two conversations, `manager` the assistant they belong to (the default one), and
  `sessions` and `interactions` are the hub's wire objects.
- `expected.main` and `expected.lead` are the ids of the authoritative cards each conversation's Needs you lists as its
  own. Android replays both lists in order. The web replays `main` alone, in any order: it docks its own cards first.
  A display copy (`mirror_of`) stands for its original. Cards drawn inside a task's or an Agent's row are
  `spec/fixtures/entries`' concern.
- All data is made up.
- Run: `cd web && npx vitest run src/lib/main-chat-cards.test.ts` and
  `cd android && ./gradlew :core:domain:test --tests '*PassedUpCardsFixtureTest*'`. Apple and HarmonyOS do not replay
  these cases yet.
