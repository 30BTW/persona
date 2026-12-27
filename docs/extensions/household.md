# Choose how to receive household reminders

For shopping and chores, choose a daily notification, to-dos, or both.
Use **Off** if you only want to check the Household page and its badge.

If notifications arrive but to-dos are missing, check whether you granted permission
to manage to-dos. If the timing looks wrong, compare the reminder time with the hub's
time zone. The daily notification becomes eligible after that time.

[Reminder preferences](../../extensions/household/persona-extension.json)

## Count household stock

Ask Assistant “I counted 1.25 kg of flour and no tea bags. How does that
compare with our records?” Choose the exact items and check the saved
units first. No shopping or stock changes occur during the comparison.

The report compares each **physical quantity** with today's estimate on the
household server. For example, if you last counted 2 kg three days ago and
recorded daily use of 0.2 kg, the estimate is 1.4 kg. A physical count of
1.25 kg is 0.15 kg lower. A first count has no previous estimate or difference.
A count of zero is a recorded quantity.

- Check the previous count date, estimated quantity, observed quantity and
  difference. A matching estimate can still be worth recording on a new day.
  An identical count already recorded today needs no further change.
- Review the findings before and after the count. Expiry dates still apply.
  Pending purchases are counted separately and never added to the estimate.
  `would_restock` means the existing restock rule would suggest a purchase
  after this count and there is no open purchase for the item.
- A missing item, a different unit or a count dated in the future needs
  review. The comparison never converts units or subtracts purchases.

**Save a selection.** The confirmation lists each selected item, ID and
change. Saving sets the observed quantities and count date together. Daily
use continues from that day. Locations, daily rates, thresholds, expiry
dates, recipes and purchases stay as they were. To receive an order, use
the purchase flow separately. If a reviewed quantity or the local day
changes, check the counts again.

For a preview, call `household_status` with `stocktake` alone. For example,

```json
{
  "stocktake": {
    "counts": [
      {"item_id": "e2", "unit": "kg", "quantity": 1.25},
      {"item_id": "e3", "quantity": 0}
    ]
  }
}
```

Replace the example IDs with exact values from `household_list`. Supply
one entry per item, up to 24 items. Omit `unit` only for a unitless item.
Use ordinary decimal notation from 0 to 1,000,000 with at most three decimal
places. The estimate and difference can show up to nine decimal places.

After confirmation, call `household_save` with `stocktake` alone. Repeat the
original `counts` in order, and include the preview's `revision` and a list
of 1–12 distinct `selected_ids` inside `stocktake`. Select only rows marked
`can_record`. Shorten the selection if the confirmation cannot show every
line. The normal host request receipt protects retries, including after a
restart. If the result is uncertain, read current quantities before trying
another request.

## Share recurring chores

Ask Assistant to divide the coming week's chores among the people at home.
Give a short name, the minutes each person can spare per day and dates they
are away. For example, “Alex has 30 minutes a day except Wednesday. Sam has
20 minutes a day. Who can take the remaining chores this week?”

The estimate starts today on the Persona server. You can choose 1–14 days
and 1–8 people, each with 1–720 minutes available on a normal day. A day
off gives that person zero available minutes. Names and availability belong
to this request. No calendar, messages or contacts are read.

### Check the load

Each scheduled chore appears once with its estimated dates. The number of
occurrences counts those dates. A job that is three days overdue appears
once today. If it repeats every two days and is completed today, its next
estimated dates are two and four days from now. Real future dates continue
to depend on when someone marks it done. Fractional intervals and durations
round up to whole days and minutes respectively.

Work already assigned to a listed person uses their available minutes
first. A job with no known duration leaves that person's affected day
unavailable for more work. An existing job on a day off can show an
overload. Chores belonging to someone outside the group stay assigned.
Undated chores are counted separately without a time estimate.

For an unassigned recurring chore, the same person must have room on
every estimated date. A 25-minute Wednesday chore cannot go to either
person in the example above. A 15-minute daily chore can go to Sam if
the rest of Sam's schedule allows it.

The planner favors assigning more distinct chores, then covering more
occurrences. For a tie it favors sharing the load relative to each person's
available time, including existing work. It retains up to 32 partial plans
at each step. When the search is limited, another combination may fit
better. Try a shorter interval or adjust availability. The preview accepts
up to 48 scheduled chore records. A longer list or an oversized preview
requires a shorter period.

### Save selected responsibilities

Review each proposed owner before confirming. Saving changes only the
responsible person on each selected chore. The assignment **continues
after the preview period** and remains on future repeats. Change or clear
it later by editing that chore. Due dates and completion history stay
unchanged. Household contacts nobody.

The `household_status` read takes `roster` alone. Set `days` and `people`.
Each entry uses `name`, `daily_minutes` and optional `days_off`. Reported
minutes combine all occurrences in the window. `complete` describes scheduled
work only. `can_assign` means at least one assignment can be saved, even if
other work needs attention.

For a selected save, `household_save` takes `roster` alone, with the original
period and people, the preview's `revision` and 1–12 `assignments`. Each
entry needs `chore_id` and the exact proposed `person`. The calculation is
checked again at save time. A stale preview or an invalid pair saves
nothing. The ordinary status and single-record save calls are unchanged.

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
