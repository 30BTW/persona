package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// fakeSoffice puts a LibreOffice first on PATH that writes "<outdir>/<input name>.pdf".
func fakeSoffice(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o700)
	calls := filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$@" >> ` + calls + `
out=""; last=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--outdir" ]; then out="$2"; shift; fi
  last="$1"; shift
done
name=$(basename "$last"); name="${name%.*}"
[ -n "$FAKE_SOFFICE_DELAY" ] && sleep "$FAKE_SOFFICE_DELAY"
printf '%%PDF-1.4 converted\n' > "$out/$name.pdf"
`
	fakeexe.WriteMode(t, filepath.Join(bin, "soffice"), script, 0o700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}
