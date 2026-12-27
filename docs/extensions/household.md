# Choose how to receive household reminders

For shopping and chores, choose a daily notification, to-dos, or both.
Use **Off** if you only want to check the Household page and its badge.

If notifications arrive but to-dos are missing, check whether you granted permission
to manage to-dos. If the timing looks wrong, compare the reminder time with the hub's
time zone. The daily notification becomes eligible after that time.

[Reminder preferences](../../extensions/household/persona-extension.json)

## Fill open meals from the pantry

Ask Assistant “Can we plan three dinners from what we already have?
Keep each under 30 minutes and leave Friday’s lunch in place.” Choose up
to seven breakfast, lunch, dinner or snack times in the next 14 days,
including today. Check the dates in the preview. They follow the local
date on the Persona server.

Household considers saved recipes with measured ingredients. By default,
a recipe appears at most once among the new meals. You can allow repeats,
choose up to 24 recipes or set a cooking time limit. A time limit excludes
recipes with no recorded duration. A short list lets you choose which
dishes suit each request. Check ingredients and food safety yourself.

### What the estimate protects

Existing planned and cooked meals keep their times. A canceled meal leaves
its time available. For each proposed dish, available means the estimated
amount left after allowing for daily use, earlier proposals and the needs
of existing planned meals across all 14 days. Pending groceries cannot
supply a meal. A recorded expiry date is the last date on which the estimate
counts that item. Check undated plans separately.

For example, suppose you have 800 g of rice, with 400 g needed tomorrow.
Tonight can use 400 g if there is no other daily use. If daily use is 50 g,
only 350 g is available for tonight’s proposal. If tomorrow’s planned meal
already has a shortage, the proposal must preserve what it can still use.

The planner first tries to fill more slots. To break ties it favors
ingredients expiring within two days of a meal, then a wider variety of
recipes. It compares up to 20,000 candidate assignments. A limited result
may leave room for a better combination. Narrow the list to explore
particular dishes. Check any gaps for occupied slots, missing measurements,
insufficient stock or a repeat limit.

### Save and change a menu

Check the dates, meal times and dishes before approving. Only the listed
proposals are saved. Occupied times and unresolved gaps stay unchanged.
No stock is deducted and no groceries are added. To change your mind,
edit or cancel an individual meal on the Household page. When you actually
cook it, ask Assistant to record cooking.

The `household_meal_suggest` read accepts `menu` alone. Its `slots` list
contains `date` in YYYY-MM-DD form and `slot` set to `breakfast`, `lunch`,
`dinner` or `snack`. Optional fields inside `menu` are `recipe_ids`,
`max_minutes` (1–1440) and `max_per_recipe` (1–7). A preview lists
available and remaining quantities for each ingredient. The latter is the
amount free after that proposal. When `can_save` is true, the
`household_meal_update` action `schedule` needs the same `menu` and
`revision`. A stale approval requires a new preview. Each save checks the
combined grocery forecast before adding any meals.

## Plan groceries and record cooking

People who already keep recipes and planned meals in Household can ask Assistant
to check the next 1–14 days, including today. For example, “Which groceries do
I still need for this week's planned meals?” The calculation uses the hub's
calendar dates and the quantities saved in Household. No order is placed.

1. **Record the amounts for one preparation.** A recipe needs a linked stock
   item for each ingredient. Give Assistant the amount of each in its current
   stock unit. Use positive quantities up to 1,000,000 with at most three decimal
   places. Each recipe supports up to 24 measured ingredients. Review all
   amounts together. A recipe saved before 0.4 still works for suggestions and
   needs measurements before its stock can be allocated.
2. **Check the plan.** The report walks the planned meals by day, meal slot and
   record ID. It subtracts quantities already allocated to earlier meals from the
   item's estimate on that day. The estimate continues to allow for recorded
   daily use. Stock is available through the expiry date and excluded afterwards.
   Undated meals are counted separately. Missing ingredients, changed units or
   unknown quantities need attention before adding groceries.
3. **Review the shopping list.** If two meals need 0.4 kg each and 0.5 kg is
   available, the shortage is 0.3 kg. With 0.1 kg already pending, the proposed
   addition is 0.2 kg. Confirming appends only that amount. Mark each purchase
   as bought when it arrives. A pending purchase never makes a meal ready to cook.
4. **Record cooking.** Select one meal still planned for today. The preview
   checks the stock currently available for that meal and shows each deduction
   and remaining amount. On confirmation, all counts and the meal status change
   in one update. The existing page action for marking a meal done continues to
   change only its status.

The forecast supports up to 56 meals and 240 ingredient lines. A large plan
or approval that cannot fit in full needs a shorter range or shorter names.
Confirming a preview after the day, quantities or relevant records change may
require another preview. No reservation is held until confirmation.

### Assistant and direct tool calls

The original `household_meal_suggest` still accepts `{}` or `limit` for ideas.
Choose one field for a preview. Use the matching `revision` from that response
for `household_meal_update`. The extension rechecks the preview against the
current records in the same storage update.

| Read field | Update action | Additional update fields |
| --- | --- | --- |
| `recipe_id` | `set_amounts` | `recipe_id` and the full `ingredients` list with `item_id`, `unit` and `amount` |
| `days` | `shop` when `can_shop` is true | The same `days` |
| `meal_id` | `cook` when `can_cook` is true | The same `meal_id` |

Persona uses the existing confirmation and request receipt protocol. A retry
with the same request ID and arguments can return the saved outcome after a
restart. The direct stdio command uses the same preview checks. It does not
present Persona's approval card or store hub request IDs.

Amounts use a separate `recipe_amount` record for each linked ingredient in
the same household space. Earlier versions keep their six existing record
types. The separate type avoids adding properties an older recipe schema would
drop. A unit change requires checking the amounts again. The planner never
guesses a conversion or the contents of an unmeasured recipe.
