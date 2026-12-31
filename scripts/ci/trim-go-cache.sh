#!/usr/bin/env bash
# Removes the Go build cache entries this job did not use, before the cache is saved.
#
# A main run restores the last run's cache, adds what it compiles and saves all of it. Go itself only removes what
# nothing used for five days. Relying on a fixed 120-minute window fails whenever main receives pushes every 10-30
# minutes: every entry written by the previous run is still well inside 120 minutes, so nothing is dropped and the
# cache snowballs to tens of gigabytes.
#
# Instead, before the build runs, `--prepare` rewinds every restored entry's mtime to two hours ago (past Go's 1-hour
# mtimeInterval in cmd/go/internal/cache) and stamps a marker file one hour ago:
#   - Any restored entry that this build actually hits has its mtime refreshed to "now" by Go (since now - mtime >= 1h).
#   - Any new entry written by this build gets mtime "now".
#   - Any restored entry unused by this build keeps its rewound mtime (two hours ago, older than the marker).
#
# After the build, running this script without `--prepare`:
#   1. Keeps everything if nothing in the cache is newer than the marker (the job failed before compiling anything).
#   2. Touches every data entry (<id>-d) referenced by a kept result entry (<id>-a), because Go leaves an existing
#      content-addressed -d file untouched when a new action produces the same output hash.
#   3. Deletes every entry not newer than the marker and removes the marker itself.
#
# Without a prior `--prepare` marker, falls back to the legacy mtime-window mode (second arg, default 120 minutes)
# against the script's own checkout mtime so standalone callers continue to work.
set -euo pipefail

mode=trim
if [ "${1:-}" = "--prepare" ]; then
  mode=prepare
  shift
fi

cache=${1:-$(go env GOCACHE)}
minutes=${2:-120}
marker_name=".persona-trim-marker"

# Compute an mtime stamp N hours in the past in UTC for `TZ=UTC0 touch -t` (portable across GNU and BSD date/touch).
utc_hours_ago() {
  local hours=$1
  date -u -d "$hours hours ago" +%Y%m%d%H%M.%S 2>/dev/null ||
    date -u -v-"${hours}H" +%Y%m%d%H%M.%S
}

if [ "$mode" = "prepare" ]; then
  [ -d "$cache" ] || exit 0
  cd "$cache"
  old_ts=$(utc_hours_ago 2)
  marker_ts=$(utc_hours_ago 1)
  # Rewind every restored entry (files and executable directories) past Go's 1-hour mtimeInterval.
  find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' -exec env TZ=UTC0 touch -t "$old_ts" -- {} +
  TZ=UTC0 touch -t "$marker_ts" -- "$marker_name"
  exit 0
fi

[ -d "$cache" ] || exit 0
size() { du -sm . | cut -f1; }
# Fallback job-start reference when `--prepare` was not run.
job_start="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
cd "$cache"

if [ -f "$marker_name" ]; then
  # A job that failed before it compiled or hit anything says nothing about the restored entries: keep them all.
  if [ -z "$(find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' -newer "$marker_name" -print -quit)" ]; then
    rm -f -- "$marker_name"
    echo "Go build cache: this job used nothing, left as it is"
    exit 0
  fi
  before=$(size)
  # A result (<id>-a) names its data (<id>-d) in its third field. Entries lie in two-letter folders.
  # Touch referenced -d entries first so reused content-addressed outputs stay newer than the marker.
  # shellcheck disable=SC2038 # the names are hexadecimal
  find . -mindepth 2 -maxdepth 2 -name '*-a' -newer "$marker_name" -exec awk '{ print substr($3, 1, 2) "/" $3 "-d" }' {} + |
    xargs -r touch -c --
  # An entry may be a folder itself (a cached program), dated as a whole.
  find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' ! -newer "$marker_name" -exec rm -rf -- {} +
  rm -f -- "$marker_name"
  echo "Go build cache: $before MB, $(size) MB after keeping only entries used in this run"
  exit 0
fi

# Legacy mtime-window fallback when called without `--prepare`.
if [ -z "$(find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' -newer "$job_start" -print -quit)" ]; then
  echo "Go build cache: this job used nothing, left as it is"
  exit 0
fi
before=$(size)
# shellcheck disable=SC2038 # the names are hexadecimal
find . -mindepth 2 -maxdepth 2 -name '*-a' ! -mmin "+$minutes" -exec awk '{ print substr($3, 1, 2) "/" $3 "-d" }' {} + |
  xargs -r touch -c --
find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' -mmin "+$minutes" -exec rm -rf -- {} +
echo "Go build cache: $before MB, $(size) MB without the entries unused for $minutes minutes"
