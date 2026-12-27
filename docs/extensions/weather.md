# Weather

## Compare times for an outing

Ask Assistant “Which two-hour stretch looks drier for a walk over the next
three days, between 9 in the morning and 6 in the evening?” Or compare two
specific times for the same city, for example a late morning and an afternoon
opening in your itinerary. Provide the actual city or use your default.

Weather uses one hourly forecast for all choices. It ranks complete matches
by the lowest peak hourly precipitation probability, then the lowest peak
gust and finally the earliest start. These are comparisons against your
preferences. They cannot establish safety, provide an official warning or
guarantee the weather at a particular location.

### Daily search

Use `weather_outings` with `hours` for the elapsed length of the activity
(1–12 hours) and optionally `days` for the number of local dates to check
(1–7, default 3, starting today). The default daily window is 08:00–20:00.
`start_hour` ranges from 0 to 23 and `end_hour` from 1 to 24. The latter
is the latest finish. Use 24 for midnight.

```json
{"hours":2,"days":3,"start_hour":9,"end_hour":18,"max_precipitation_percent":25}
```

The search starts at future hourly forecast boundaries and respects the
city's clock changes. Each date lists the number of starts checked, how many
matched and the best match if any. A day can have no time left for the
activity. `best_date` appears only when at least one day has a complete match.
The counts for missing observations and for unmet preferences are separate.
A single candidate can miss several limits.

### Compare exact times

Pass `windows` instead of daily search fields. Supply up to 12 pairs of
`start` and `end` timestamps, each with an explicit UTC offset or `Z`.
Use whole minutes. For example, a 90-minute outing starting on the half hour
can be compared to one starting on the hour.

```json
{
  "city": "Berlin",
  "windows": [
    {"start": "2027-04-10T10:30:00+02:00", "end": "2027-04-10T12:00:00+02:00"},
    {"start": "2027-04-10T14:00:00+02:00", "end": "2027-04-10T15:30:00+02:00"}
  ]
}
```

Replace the example dates with dates in the forecast. Each interval may cross
midnight and last up to 12 elapsed hours. The results keep the original
one-based numbers and show times in the city's time zone. Only matches appear
in `ranked_window_numbers`. Entries already in progress, outside the available
forecast, missing observations or outside preferences stay visible with a reason.

Both modes accept `min_c` and `max_c` in Celsius, `max_gust_kmh` in km/h,
and `max_precipitation_percent` in percent. Limits include the boundary.
Weather compares the original values before converting results to your saved
temperature and wind units.

### What the forecast covers

[Open-Meteo documents the time basis for each field](https://open-meteo.com/en/docs).
For 10:00–11:00, the tool looks up precipitation probability and maximum gusts
reported at 11:00. It checks temperature samples at both endpoints. A partial
hour uses the entire overlapping hour. `sample_from` and `sample_through` show
the boundaries used. The largest hourly probability helps compare options.
Weather does not estimate a combined probability for the whole outing.

Weather requests a fixed eight-day series to include a following boundary
for the last search date. It uses Unix timestamps and the returned time zone.
It sends city coordinates to the forecast provider and may look up a city
name. Candidate times, preferences and itinerary details stay local. The
extension can reuse its forecast for ten minutes and rechecks the current
time on every search. `read_at` is the retrieval time. `as_of` is the
comparison time. Neither is the model's issue time.

## Distinguish missing pollen data from zero

A missing pollen reading for a city means the provider has no value for that
place or hour. A reported zero is an observation. Do not read a missing value as zero.

Check which city and hour you are viewing. The current air quality can be available
even when the forecast lacks pollen observations.

[How Weather reads the forecast](../../extensions/weather/air.go) · [Examples with unavailable readings](../../extensions/weather/air_outlook_test.go)
