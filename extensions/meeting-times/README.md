# Meeting Times

Ask Assistant “Find a 45-minute call next week that works in Paris and New
York. Show both local times.” This optional Persona extension compares the
hours you supply. It never connects to a calendar, looks up contacts, stores
your schedules, books a room or sends an invitation.

Use short group labels if they help. A time zone alone is enough for someone
who is usually available Monday through Friday from 09:00 to 17:00. Include
known commitments and days off when they matter. Only the supplied constraints
are checked. Verify other commitments with participants before making plans.

## Find shared time

The first participant sets the organizer's calendar dates and grid of start
times. For example, this `meetingtimes_find` request compares a split shift
with a workday in another time zone. Replace the date and schedules with
your own. The weekday list uses Monday as 1 through Sunday as 7.

```json
{
  "participants": [
    {
      "zone": "Europe/Paris",
      "hours": [
        {"start": "09:00", "end": "12:00"},
        {"start": "13:30", "end": "18:00"}
      ],
      "days_off": ["2028-03-01"]
    },
    {
      "zone": "America/New_York",
      "hours": [{"start": "08:00", "end": "15:00", "weekdays": [1, 2, 3, 4, 5]}],
      "busy": [
        {"start": "2028-02-29T09:00:00-05:00", "end": "2028-02-29T10:15:00-05:00"}
      ]
    }
  ],
  "from": "2028-02-28",
  "days": 5,
  "duration_minutes": 45,
  "step_minutes": 30,
  "limit": 3
}
```

- Compare 2–8 participants. Supply a named time zone from the
  [IANA database](https://www.iana.org/time-zones) or UTC. An optional
  `label` can have up to 32 characters. Avoid addresses or event details.
- Give each person up to four `hours` windows, 28 distinct `days_off` and
  16 `busy` intervals. Omit `hours` for the weekday default. Overlapping or
  adjoining windows work together. Use 00:00–24:00 for a whole available day.
- A shift from 22:00 to 06:00 starts on the listed weekdays. Its early
  hours carry over to the following day. A day off excludes the entire
  actual local date, including any part of an overnight shift on that date.
- Busy times use explicit offsets and whole minutes. An appointment ending
  at 12:00 allows another one to start at 12:00. Even one minute of overlap
  removes a candidate.
- The search considers upcoming starts on 1–14 consecutive organizer
  dates, starting at `from`. The default is 7 dates. The meeting can end on
  the next date if every participant remains available. Durations range
  from 1 to 240 elapsed minutes, default 30. Choose a 15, 30 or 60 minute
  grid, default 30. Up to five options can be returned, default three.

### Read the results

Each choice gives one absolute interval plus everyone's local dates, times
and offsets. The search counts every matching start, including overlapping
possibilities. It presents alternatives on distinct dates first, then fills
remaining places with non-overlapping options.

The margin for a person is the smaller of the free time immediately before
and after the meeting, capped at two hours on each side. Ranking maximizes
the smallest individual margin, then the total margin, then favors the
earlier instant. This gives priority to someone close to a shift boundary
even when everyone else has plenty of time.

`coverage` counts how many candidate starts each participant could attend.
For a conflict, the first unavailable minute determines its category. Time
off takes precedence over working hours and then busy intervals. If no time
fits, `conflict_example` illustrates a conflict involving as few participants
as possible. It has no export token. A search containing no upcoming starts
can also have no example.

## Check one time

Use `meetingtimes_check` with the same `participants` and `duration_minutes`
and one `start` timestamp such as `2028-02-28T15:00:00Z`. Omit the date
range, grid and limit. This is also useful for times outside the search
grid. The check shows the first conflict in each local zone. A past
instant can be checked but cannot produce a calendar file.

All durations are elapsed time. The planner indexes real minutes and applies
local weekday and clock rules at each minute. The two occurrences of a
repeated wall time therefore have distinct offsets. A skipped hour contributes
no starts. The extension bundles time-zone data for hosts without a local copy.

## Prepare a private calendar file

On request, use `meetingtimes_calendar` with the original participants and
duration, the chosen time's `start` and `preview`, and a short `title`.
A changed schedule, past start or unavailable participant requires another
check. The extension returns [iCalendar](https://www.rfc-editor.org/rfc/rfc5545)
text for one private event. Save the decoded `icalendar` string as a UTF-8
`.ics` file to import locally. The file contains the requested title and UTC
times. Participant labels, time zones, availability and conflicts stay out
of it. No attendees, alarms or invitation requests are created.

## Integration

This standalone package uses three read-only Assistant tools and starts on
demand. It requires no settings, account, network access or storage. Weekly
Review's own appointment flow remains independent. Install Meeting Times from
the Persona extension marketplace when available.

The tests use fixed clocks, synthetic schedules and the SDK's in-process
host. They cover request validation, timezone transitions, split shifts,
minute-level conflicts, candidate ranking, localization and calendar output.
