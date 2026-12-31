# The hub's web client swapped in from a tar stream on stdin. scripts/deploy/deploy.sh (upload_web) sends this over ssh
# after the state root's prefix, which sets PERSONA_HOME. The new build goes to web.new, then takes web's place by
# renames.
#
# Recent distinct builds' hashed assets go along into the new one, never over a file of the new build: a page still
# open across frequent redeploys loads its lazy chunks (dialogs, panes, pages) instead of a 404, which the hub answers
# for a missing assets/ file (#20716, #51255). Each build records its own non-hidden assets in .assets-own (a hidden
# file, which the hub does not serve) and records retained prior generations in assets/.assets-keep (also hidden under
# assets/, so the hub returns 404 for it and hub_action.py validates it strictly). Redeploying a build whose assets/*
# list is identical to the current build's does not advance or evict retained prior generations.
set -e
root=${PERSONA_HOME:?web-swap: PERSONA_HOME must be set}
case "$root" in
  /*) ;;
  *) echo "web-swap: PERSONA_HOME must be an absolute path" >&2; exit 2 ;;
esac
# Lexically normalize to reject root-equivalent paths (/, ///, /., /a/.., etc.).
rem="$root"
norm=""
while [ -n "$rem" ]; do
  rem=${rem#/}
  [ -n "$rem" ] || break
  case "$rem" in
    */*) part=${rem%%/*}; rem=${rem#*/} ;;
    *) part=$rem; rem="" ;;
  esac
  case "$part" in
    ""|".") ;;
    "..") norm=${norm%/*} ;;
    *) norm="$norm/$part" ;;
  esac
done
if [ -z "$norm" ]; then
  echo "web-swap: PERSONA_HOME must not be /" >&2
  exit 2
fi
for check_dir in "$root" "$norm"; do
  if [ -d "$check_dir" ]; then
    phys=$(cd -P -- "$check_dir" 2>/dev/null && pwd -P) || phys=""
    if [ "$phys" = "/" ]; then
      echo "web-swap: PERSONA_HOME must not be /" >&2
      exit 2
    fi
  fi
done
while [ "${root%/}" != "$root" ]; do
  root=${root%/}
done
# Retention tuning (env overrides for ops/tests): keep up to KEEP_BUILDS prior distinct builds within KEEP_HOURS,
# capped at MAX_EXTRA retained files so disk usage stays bounded.
keep_builds=${PERSONA_WEB_ASSET_KEEP_BUILDS:-6}
keep_hours=${PERSONA_WEB_ASSET_KEEP_HOURS:-4}
max_extra=${PERSONA_WEB_ASSET_MAX_EXTRA:-6000}
case "$keep_builds" in ''|*[!0-9]*) keep_builds=6 ;; esac
case "$keep_hours" in ''|*[!0-9]*) keep_hours=4 ;; esac
case "$max_extra" in ''|*[!0-9]*) max_extra=6000 ;; esac
now_epoch=${PERSONA_WEB_SWAP_NOW:-$(date -u +%s)}
case "$now_epoch" in ''|*[!0-9]*) now_epoch=$(date -u +%s) ;; esac
cutoff_epoch=$((now_epoch - keep_hours * 3600))
[ "$cutoff_epoch" -ge 0 ] || cutoff_epoch=0

# Validate that a relative path is strictly under assets/, has no traversal or hidden segments, and has no symlinks.
is_safe_asset_path() {
  _f=$1
  case "$_f" in
    assets/*) ;;
    *) return 1 ;;
  esac
  case "/$_f/" in
    */../*|*/./*|*//*|*/.*) return 1 ;;
  esac
  return 0
}

is_safe_regular_copy() {
  _f=$1
  [ -f "$root/web/$_f" ] && [ ! -e "$root/web.new/$_f" ] && [ ! -L "$root/web.new/$_f" ] || return 1
  _check="$_f"
  while :; do
    if [ -L "$root/web/$_check" ] || [ -L "$root/web.new/$_check" ]; then
      return 1
    fi
    case "$_check" in
      */*) _check=${_check%/*} ;;
      *) break ;;
    esac
  done
  return 0
}

trap 'rm -rf "$root/web.new"' EXIT
rm -rf "$root/web.new"
mkdir -p "$root/web.new"
tar -xzf - -C "$root/web.new"
(cd "$root/web.new" && if [ -d assets ]; then find assets -type f ! -name '.*' ! -path '*/.*' | LC_ALL=C sort > .assets-own; else : > .assets-own; fi)
if [ -d "$root/web/assets" ] && [ ! -L "$root/web/assets" ]; then
  # Build a sorted list of the previous build's own assets; for a build deployed before .assets-own existed, take all.
  prev_own_src="$root/web/.assets-own"
  prev_own_sorted="$root/web.new/.assets-prev-sorted"
  if [ -f "$prev_own_src" ] && [ ! -L "$prev_own_src" ]; then
    LC_ALL=C sort -u "$prev_own_src" > "$prev_own_sorted"
  else
    (cd "$root/web" && find assets -type f ! -name '.*' ! -path '*/.*' | LC_ALL=C sort) > "$prev_own_sorted"
  fi

  # Determine whether the incoming build's asset set changed relative to the previous build.
  same_build=0
  if cmp -s "$root/web.new/.assets-own" "$prev_own_sorted" 2>/dev/null; then
    same_build=1
  fi

  # Assemble candidate retained generations into a temporary keep file:
  # Format: "@ <epoch>" generation header followed by safe "assets/..." paths (one per line), newest generation first.
  keep_tmp="$root/web.new/.assets-keep.tmp"
  : > "$keep_tmp"
  gens_kept=0

  # When the web build actually changed, record the outgoing build's own non-current assets as the newest prior generation.
  if [ "$same_build" = 0 ] && [ "$keep_builds" -gt 0 ]; then
    gen_tmp="$root/web.new/.assets-gen.tmp"
    : > "$gen_tmp"
    while IFS= read -r f; do
      is_safe_asset_path "$f" || continue
      is_safe_regular_copy "$f" || continue
      printf '%s\n' "$f"
    done < "$prev_own_sorted" > "$gen_tmp"
    if [ -s "$gen_tmp" ]; then
      printf '@ %s\n' "$now_epoch" >> "$keep_tmp"
      cat "$gen_tmp" >> "$keep_tmp"
      gens_kept=1
    fi
    rm -f "$gen_tmp"
  fi

  # Carry forward existing retained generations from assets/.assets-keep while within keep_builds and keep_hours.
  old_keep="$root/web/assets/.assets-keep"
  if [ -f "$old_keep" ] && [ ! -L "$old_keep" ] && [ "$keep_builds" -gt 0 ]; then
    cur_ts=""
    gen_tmp="$root/web.new/.assets-gen.tmp"
    : > "$gen_tmp"
    flush_gen() {
      if [ -n "$cur_ts" ] && [ -s "$gen_tmp" ] && [ "$gens_kept" -lt "$keep_builds" ]; then
        if [ "$keep_hours" -eq 0 ] || [ "$cur_ts" -ge "$cutoff_epoch" ]; then
          printf '@ %s\n' "$cur_ts" >> "$keep_tmp"
          cat "$gen_tmp" >> "$keep_tmp"
          gens_kept=$((gens_kept + 1))
        fi
      fi
      : > "$gen_tmp"
    }
    while IFS= read -r line; do
      case "$line" in
        "@ "*)
          flush_gen
          ts=${line#"@ "}
          case "$ts" in
            ''|*[!0-9]*) cur_ts="" ;;
            *) cur_ts="$ts" ;;
          esac
          ;;
        *)
          [ -n "$cur_ts" ] || continue
          is_safe_asset_path "$line" || continue
          is_safe_regular_copy "$line" || continue
          printf '%s\n' "$line" >> "$gen_tmp"
          ;;
      esac
    done < "$old_keep"
    flush_gen
    rm -f "$gen_tmp"
  fi

  # Copy retained assets newest-generation-first up to max_extra, writing the exact kept list into assets/.assets-keep.
  copied=0
  final_keep="$root/web.new/.assets-keep.final"
  : > "$final_keep"
  gen_out="$root/web.new/.assets-gen-out.tmp"
  : > "$gen_out"
  cur_ts=""
  flush_out() {
    if [ -n "$cur_ts" ] && [ -s "$gen_out" ]; then
      printf '@ %s\n' "$cur_ts" >> "$final_keep"
      cat "$gen_out" >> "$final_keep"
    fi
    : > "$gen_out"
  }
  while IFS= read -r line; do
    case "$line" in
      "@ "*)
        flush_out
        cur_ts=${line#"@ "}
        ;;
      *)
        [ "$copied" -lt "$max_extra" ] || continue
        if is_safe_asset_path "$line" && is_safe_regular_copy "$line"; then
          mkdir -p "$root/web.new/$(dirname "$line")"
          cp -p -- "$root/web/$line" "$root/web.new/$line"
          printf '%s\n' "$line" >> "$gen_out"
          copied=$((copied + 1))
        fi
        ;;
    esac
  done < "$keep_tmp"
  flush_out
  if [ -s "$final_keep" ]; then
    mkdir -p "$root/web.new/assets"
    mv "$final_keep" "$root/web.new/assets/.assets-keep"
  else
    rm -f "$final_keep"
  fi
  rm -f "$prev_own_sorted" "$keep_tmp" "$gen_out"
fi
rm -rf "$root/web.old"
had_old=0
if [ -d "$root/web" ]; then
  mv "$root/web" "$root/web.old"
  had_old=1
fi
if ! mv "$root/web.new" "$root/web"; then
  if [ "$had_old" = 1 ] && [ ! -e "$root/web" ] && [ -d "$root/web.old" ]; then
    mv "$root/web.old" "$root/web" || true
  fi
  exit 1
fi
trap - EXIT
rm -rf "$root/web.old"
