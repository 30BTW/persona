#!/usr/bin/env bash
# Removes the Go build cache entries this job did not use, before the cache is saved.
#
# A main run restores the last run's cache, adds what it compiles and saves all of it. Go itself only removes what
# nothing used for five days, so the cache grew by about 0.5 GB a run (1.0 to 5.5 GB in 20 hours on 2026-12-22) and
# crowded the repository's 10 GB.
#
# Go dates an entry when a build uses it, unless its date is less than an hour old (cmd/go/internal/cache,
# mtimeInterval), and a restored entry keeps the date it was saved with. A job that may run for 60 minutes has thus used
# nothing older than 120 minutes when it ends, with one exception, dated here first: the data of a new result that came
# out the same as an old one keeps its old date. An entry removed by mistake is made again, nothing else.
set -euo pipefail
cache=${1:-$(go env GOCACHE)}
minutes=${2:-120}
[ -d "$cache" ] || exit 0
size() { du -sm . | cut -f1; }
# The job checks this file out as it starts, before it restores the cache.
job_start="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
cd "$cache"
# A job that failed before it compiled anything says nothing about the restored entries: keep them all.
if [ -z "$(find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' -newer "$job_start" -print -quit)" ]; then
  echo "Go build cache: this job used nothing, left as it is"
  exit 0
fi
before=$(size)
# A result (<id>-a) names its data (<id>-d) in its third field. Entries lie in two-letter folders.
# shellcheck disable=SC2038 # the names are hexadecimal
find . -mindepth 2 -maxdepth 2 -name '*-a' ! -mmin "+$minutes" -exec awk '{ print substr($3, 1, 2) "/" $3 "-d" }' {} + |
  xargs -r touch -c --
# An entry may be a folder itself (a cached program), dated as a whole.
find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' -mmin "+$minutes" -exec rm -rf -- {} +
echo "Go build cache: $before MB, $(size) MB without the entries unused for $minutes minutes"
