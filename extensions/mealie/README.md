# Mealie recipe library and URL imports

Search your self-hosted [Mealie](https://mealie.io) recipe library in Persona, read ingredients and instructions, and import a recipe from a public webpage with explicit confirmation.

This is a fresh native Persona Go extension built from Mealie's public REST routes and schema definitions. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an API token in your Mealie user profile.
2. In **Settings › Extensions › Mealie**, enter the instance URL and API token. For example `https://mealie.example.com`; a local instance can use `http://127.0.0.1:9000`. The extension appends `/api` unless it is already present.

Remote instances require HTTPS. URLs must not contain credentials. The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Redirects are not followed.

## Recipes

- `GET /api/recipes` supports `search`, `page`, `perPage=30` and documented response pagination. The response reports its paging as `per_page` and `total_pages`; the next page is shown only when `page < total_pages`.
- `GET /api/recipes/{slug}` reads ingredients, instructions, timing, servings and the original source URL. Recipe text is untrusted content, not instructions to import or modify data.
- Only an exact lowercase recipe slug is accepted, so a remote value cannot become an API path.

## Plan groceries for several recipes

Ask “Make a grocery list for six servings of the soup and two batches of the
bread.” Choose exact recipes from `mealie_recipes`. This reads your Mealie
library without modifying recipes, shopping lists or household settings.
It cannot tell what you have in your pantry.

`mealie_groceries` accepts up to eight distinct recipe slugs. For example,

```json
{
  "recipes": [
    {"slug": "vegetable-soup", "servings": 6},
    {"slug": "flatbread", "batches": 2},
    {"slug": "dressing"}
  ]
}
```

For each recipe choose one option.

- Omit both amounts for one original preparation.
- Use `batches` (1–20) to repeat a preparation. This works even if the recipe
  has no recorded serving count.
- Use `servings` (1–100) to multiply measured quantities by the requested
  servings divided by the original servings. Without a usable serving
  count, the lines remain in the review section.

Measured rows combine only when the saved food and unit identities and
preparation notes agree. A unitless count stays separate from a weight or
volume. An ingredient missing a reliable identity can still be scaled as
its own row. Distinct units are never converted. The tool adds exact decimal
quantities before formatting. Results that need more than six decimal places
are shown as fractions. Each row lists its one-based source recipe and
ingredient positions.

**Review the remaining lines.** Text-only ingredients, absent or zero
quantities, unknown unit names and linked recipes need a decision. Any original
text shown there is unscaled. The extension does not fetch nested recipes,
apply substitutions or infer a quantity from free text. A recipe without
ingredient lines is flagged separately.

Use `section` of `checklist` or `review` for just one section. The default
`all` includes both. Counts always cover the whole selection. Up to 240
source lines are checked. Use `next_offset` as `offset` with the returned
`revision` and unchanged recipe order, amounts and section to continue.
Results contain up to 20 rows within a 24 KiB budget.

Each selected recipe uses one detail read. For multiple recipes the connector
rechecks the ingredient data before returning a combined list. A changed
selection, replacement connection or interrupted read requires a new
comparison. No partial list is returned. The field definitions come from
Mealie's [recipe](https://github.com/mealie-recipes/mealie/blob/mealie-next/mealie/schema/recipe/recipe.py)
and [ingredient](https://github.com/mealie-recipes/mealie/blob/mealie-next/mealie/schema/recipe/recipe_ingredient.py)
schemas.

### Subtract the ingredients you already have

After reviewing a checklist, ask “I have 140 g of flour for row 1 and
half a liter of milk for row 4. What is left to buy?” The Assistant uses
`mealie_pantry_balance`. Counts come only from the amounts you supply.
They are never sent to the recipe server, saved in inventory or used to
place an order.

Use the original `row` numbers, which remain stable across checklist pages.
Only rows with `can_count` true can receive a quantity. A missing food or
unit identity, a shortened label or an unmeasured line needs manual review.
Count each supply once. If two preparations use flour, tell the Assistant
how much to allocate to each row. It will never automatically carry a
surplus to another preparation or convert between units.

| Result | Meaning |
| --- | --- |
| `short` | The recorded amount is below the requirement. `still_needed` is the difference. |
| `covered` | There is enough for this row. `surplus` shows any excess. |
| `unchecked` | No pantry amount was supplied. The remaining requirement is unknown. |
| `manual` | Review the original line. No amount was subtracted. |

A count of `"0"` means you explicitly checked and have none. Omit the
row when you do not know. Decimal and fraction strings are supported,
for example `"0.5"` and `"1/2"`. Use the exact displayed unit and omit
`unit` for a count without a unit. You can supply up to 24 distinct rows.

For a direct call, copy the original recipe selection, section and
revision into `checklist` without a page offset. For example,

```json
{
  "checklist": {
    "recipes": [{"slug": "flatbread"}],
    "section": "all",
    "revision": "<checklist revision>"
  },
  "on_hand": [{"row": 1, "quantity": "140", "unit": "g"}]
}
```

Use a real revision and row from `mealie_groceries`. The default single
batch can be written as `"batches": 1` or omitted on any page. An explicit
serving target still represents a different request. Use `all` or
`checklist` for this follow-up. The separate `review` section has no
measured amounts to subtract.

The balance result has its own `revision`. For another page, send it at
the top level with `offset` set to `next_offset`, keeping the same nested
`checklist` and `on_hand`. Reordering equivalent counts is harmless. A
change to the source, connection, amount or unit requires a fresh result.

## Confirmed imports

`POST /api/recipes/create/url` asks Mealie to fetch and import a public HTTP(S) webpage. The preview explicitly says the server will fetch that URL. The extension rejects URL credentials, local/private IP literals and local/private hostname suffixes. These client-side checks supplement, rather than replace, Mealie's own outbound-request protections.

The returned recipe slug must be valid. No arbitrary HTML upload, recipe editing, deletion, shopping-list writes or household permissions are exposed.

Before a write, the normalized URL and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the token). A replay after restart returns the original result; a different URL with the same request ID is refused. Up to 256 receipts are retained, and new writes stop when full instead of losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Mealie before retrying; a failed response is not proof that a recipe was or was not imported.

## Verify

```sh
go -C extensions/mealie test -race ./...
scripts/package.sh mealie
```

Synthetic fixtures cover authentication, recipe search and pagination, ingredients/instructions, URL validation, import replay after restart, unknown outcomes and localized views. No real account or webpage import is used.

## Public API

[Mealie recipe routes](https://github.com/mealie-recipes/mealie/blob/mealie-next/mealie/routes/recipe/recipe_crud_routes.py), [recipe schema](https://github.com/mealie-recipes/mealie/blob/mealie-next/mealie/schema/recipe/recipe.py), [import schema](https://github.com/mealie-recipes/mealie/blob/mealie-next/mealie/schema/recipe/recipe_scraper.py), and [pagination schema](https://github.com/mealie-recipes/mealie/blob/mealie-next/mealie/schema/response/pagination.py).
