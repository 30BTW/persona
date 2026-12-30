#!/bin/sh
basedir=$(dirname "$(echo "$0" | sed -e 's,\\,/,g')")

case `uname` in
    *CYGWIN*|*MINGW*|*MSYS*)
        if command -v cygpath > /dev/null 2>&1; then
            basedir=`cygpath -w "$basedir"`
        fi
    ;;
esac

if [ -z "$NODE_PATH" ]; then
  export NODE_PATH="/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/codex/bin/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/codex/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/node_modules"
else
  export NODE_PATH="/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/codex/bin/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/codex/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/@openai+codex@0.180.0/node_modules:/home/me/.local/share/pnpm/global/5/.pnpm/node_modules:$NODE_PATH"
fi
if [ -x "$basedir/node" ]; then
  exec "$basedir/node"  "$basedir/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/codex/bin/codex.js" "$@"
else
  exec node  "$basedir/global/5/.pnpm/@openai+codex@0.180.0/node_modules/@openai/codex/bin/codex.js" "$@"
fi
