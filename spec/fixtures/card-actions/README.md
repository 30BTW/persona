# Card actions fixtures

These cases pin each pending card's class and its secondary actions as the hub declares them (#24104,
`schema/wire/card-actions.schema.json`). One table for every client: the Go side is held to it (`server/internal/proto`
for an Agent's cards, the reply draft and the write-back; `server/internal/assistant/todo/projection` for task
decisions), and the web and iPhone clients can read the same file when they move to these fields.

`cases.json` has `schema_version: 1` and `cases`. Each case has a descriptive `name`, a `description`, an `input`, the
`expected` card (`PendingCard`: `card_class` and the ordered `actions`, each `{key, disabled?}`; `{}` for no card at
all) and `today`, what each client does now.

`input.shape` says where the card is carried and what the rest of `input` is:

| shape | Carried as | `input` |
| --- | --- | --- |
| `decision` | `TodoDecisionAsk.card` on the to-do's `ask` | `facts`: the to-do as the projection reads it (`ask`, `supervision`, `decision_review`, `done_at`); `expired`: the ask is an expired question's form |
| `interaction` | `Interaction.card`, written by the card's own JSON | `interaction`: the card as the wire carries it |
| `reply_draft` | the `message` feed item's `body.card` | nothing: every waiting draft has the same card |
| `write_back` | the `inbox_suggestion` feed item's `body.card` | nothing: the class only; its buttons are the item's suggestion's `offers.actions` (`spec/fixtures/inbox-offers/suggestions.json`, `later` among them) |

## What the actions are

Only the actions beside the answer: putting the card aside (`later`, `dismiss`), answering it another way
(`ask_in_main`, `write_other`), declining a question (`skip`) and answering it on the computer (`hand_back`). A card's
own answers (options, Allow and Deny, Always allow, a sender, editing the text), navigation (View in Chat, Open in
Inbox), a client's own second confirmation and recovery (retry, reopen) are not actions here. A decision's fixed
answers (`decide_yourself`, `not_what_i_asked`, `explain_first`) stay in its `responses`.

The words, the menu groups and where a client draws each action are the client's. Today the web client groups a task
decision's ⋯ as "Put it aside" (`later`, `dismiss`) and "Answer another way" (`ask_in_main`, with the fixed answers and
the options past the fourth); no other card's ⋯ has groups, and the iPhone client has none.

`disabled` means drawn but not usable, for a reason the hub knows. Today that is Don't handle (`dismiss`) on an ask
no decision review waits on (no `decision_review`: the to-do is done, its review moved on, or the ask is a verification
or an expired question): the hub's dismiss route refuses it then (`409 decision_review_changed`). The web client draws
it usable there and shows that error when it is pressed; the iPhone client greys it. A client's own reasons (a request
under way, a device that may not answer this session) apply on top of any action.

## Which client the table follows

The table follows the web client's current rules, which already read hub fields, with one exception: Don't handle is
disabled where the hub's own route refuses it (above), as the iPhone client already has it. Where a client offers
something else today, `today.differs` names the actions that differ; neither client reads these fields yet, so nothing
anyone sees changes with the table. Which behaviour both clients follow when they start reading it is decided before
that change. `today.ios` says "not checked" where that client was not read.
