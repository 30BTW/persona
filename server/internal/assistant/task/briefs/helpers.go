package briefs

import (
	"crypto/rand"
	"encoding/hex"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	clip    = textfmt.Clip
	oneLine = textfmt.OneLine
)

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// LimitText truncates the request to RequestMax runes and marks it truncated.
func (r *BriefRequest) LimitText() {
	if utf8.RuneCountInString(r.Text) > RequestMax {
		r.Text, r.Truncated = string([]rune(r.Text)[:RequestMax]), true
	}
}
