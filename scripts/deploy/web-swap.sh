# The hub's web client swapped in from a tar stream on stdin. scripts/deploy/deploy.sh (upload_web) sends this over ssh
# after the state root's prefix, which sets PERSONA_HOME. The new build goes to web.new, then takes web's place by
# renames.
#
# The previous build's own hashed assets go along into the new one, never over a file of the new build: a page still
# open from before loads its lazy chunks (dialogs, panes, pages) instead of a 404, which the hub answers for a missing
# assets/ file (#20716). Each build records its own list in .assets-own (a hidden file, which the hub does not serve),
# so the directory holds the current and the previous build, not every build ever.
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
trap 'rm -rf "$root/web.new"' EXIT
rm -rf "$root/web.new"
mkdir -p "$root/web.new"
tar -xzf - -C "$root/web.new"
(cd "$root/web.new" && if [ -d assets ]; then find assets -type f > .assets-own; else : > .assets-own; fi)
if [ -d "$root/web/assets" ] && [ ! -L "$root/web/assets" ]; then
  # a build deployed before the lists existed: all of its assets, once
  own="$root/web/.assets-own"
  if [ ! -f "$own" ] || [ -L "$own" ]; then
    own="$root/web.new/.assets-previous"
    (cd "$root/web" && find assets -type f > "$own")
  fi
  (cd "$root/web" && while IFS= read -r f; do
    case "$f" in
      assets/*) ;;
      *) continue ;;
    esac
    case "/$f/" in
      */../*|*/./*|*//*) continue ;;
    esac
    [ -f "$f" ] && [ ! -e "$root/web.new/$f" ] && [ ! -L "$root/web.new/$f" ] || continue
    check="$f"
    safe=1
    while :; do
      if [ -L "$check" ] || [ -L "$root/web.new/$check" ]; then
        safe=0
        break
      fi
      case "$check" in
        */*) check=${check%/*} ;;
        *) break ;;
      esac
    done
    [ "$safe" = 1 ] || continue
    mkdir -p "$root/web.new/$(dirname "$f")"
    cp -p -- "$f" "$root/web.new/$f"
  done < "$own")
  rm -f "$root/web.new/.assets-previous"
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
