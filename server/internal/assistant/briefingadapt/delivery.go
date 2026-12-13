package briefingadapt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

func FallbackKey(refID string, due time.Time) string {
	return refID + "@" + due.UTC().Format(time.RFC3339Nano)
}

func FallbackID(refID string, due time.Time) string {
	sum := sha256.Sum256([]byte(refID + "\x00" + due.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:16])
}

type delivery struct {
	target     func(context.Context, modapi.BriefTaskInfo, modapi.BriefScheduleRun) (string, modapi.BriefDevice, bool)
	claim      func(context.Context, string) bool
	appendOnce func(context.Context, string, string, string, string, any) error
	fallback   func(context.Context, modapi.BriefFallbackSend)
	listed     func(*modapi.BriefSnapshot)
	mirror     func(context.Context, assistantwire.LarkMirror, string, []modapi.BriefCardPage, string, func())
}

func newDelivery(schedule schedule, feed feedWriter, port channels) delivery {
	var out delivery
	if schedule != nil {
		out.claim = schedule.ClaimFallbackReceipt
	}
	if feed != nil {
		out.appendOnce = feed.AppendOnce
	}
	if port != nil {
		out.target = port.ResolveFallbackTarget
		out.fallback = port.SendFallback
		out.listed = port.MarkListed
		out.mirror = func(ctx context.Context, to assistantwire.LarkMirror, lang string, pages []modapi.BriefCardPage, key string, sent func()) {
			cards, fallbacks := make([]*assistantwire.BotCard, len(pages)), make([]string, len(pages))
			for index, page := range pages {
				cards[index], fallbacks[index] = page.Card, page.Fallback
			}
			port.PostMirror(ctx, to, lang, cards, fallbacks, key, sent)
		}
	}
	return out
}

func (out delivery) admit(channel, occurrence string) bool {
	if occurrence == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return out.claim != nil && out.claim(ctx, "sent:"+channel+":"+occurrence)
}

func (r *Runner) PostMirror(ctx context.Context, to assistantwire.LarkMirror, lang string, pages []modapi.BriefCardPage, key string, sent func()) {
	if r.delivery.mirror != nil {
		r.delivery.mirror(ctx, to, lang, pages, key, sent)
	}
}
