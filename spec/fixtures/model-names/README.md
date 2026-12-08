# model-names

How every client names a model (#26534): the name a person reads for a model id, the context window its id carries,
and whether the model that answered is the one picked.

- `display`: `[id, name, context]`. `name` is the id as people read it, without where it runs (a gateway's route,
  Bedrock's region and vendor, Vertex's `@date`, a snapshot's date stamp) and without its context-window marker;
  `context` is what that marker says (`"1M"`), `""` when there is none. Requests always carry the raw id.
- `same`: `[picked, answered, same]`. Whether a reply written by `answered` (what the transcript or gateway reported)
  ran the model `picked`. A reply that did not is said on that reply ("Answered by X (you picked Y)").

Checked by the hub (`server/internal/modelname`: `Display`, `ContextSize`, `Same`) and the web
(`web/src/lib/model-display.test.ts`). A new client implements the same file before it names a model.
