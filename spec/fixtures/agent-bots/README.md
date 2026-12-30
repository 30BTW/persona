# agent-bots

What the row of an Orca bot says in Agents → Bots (`GET /api/v1/agents/sessions`, #41188): the `bot` object and the row fields that go with it. The meaning of each field is in `docs/protocol/protocol.md` ("An Orca bot's row"). All names, ids and paths are invented.

`rows.json` is a list of cases:

| Field | Meaning |
| --- | --- |
| `name` | what the case shows |
| `computer` | the computer the bot runs on: `id`, `name` (empty when unknown) and whether it can be reached (`reachable`); `chats` when it lists, opens and starts its bots' chats |
| `roster` | the bot as the computer's node answers it in `agentbot.roster` (`proto.OrcaBot`) |
| `row` | what the apps get: `title`, `previewText`, `canSend`, `rankTimeMs` and `bot`. A field that is not there is left out of the answer, not sent empty |

The server decides all of it. A client decodes `row` and draws it, and never works out a status or a count from the other fields. There is a case for every `status`; a client reads a value it does not know as `idle`.

`order.json` is a list of cases for the order of the bots (#50238): `rows` as they come, with `status` and `rankTimeMs`, the user's `pins`, and what must come of it: `order`, the ids, and `needsYou`, how many bots wait on the user. The server sends the bots in this order. A client that merges pages, or talks to an older server, sorts them the same way.

`chats.json` is a list of cases for `GET /api/v1/agents/sessions/{id}/chats` (#50238): `node`, the chats as the computer answers them (`proto.OrcaBotChats`), `mayCreate`, whether the one asking may start a chat, and the `response`.

## Who reads it

| Consumer | File |
| --- | --- |
| Server (Go) | `server/internal/agents/bot_row_test.go` (`rows.json`), `server/internal/agents/bot_fixtures_test.go` (`order.json`, `chats.json`) |
| Web (TypeScript) | `web/src/lib/agents.test.ts` (`order.json`), `web/src/lib/bot-chats.test.ts` (`chats.json`) |
| iOS (Swift) | `apple/PersonaTests/PersonalAgentBotTests.swift` |
