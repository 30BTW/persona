package volcvideo

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// consoleURL is the Ark console's API key page, where the owner copies a key and turns models on.
const consoleURL = "https://console.volcengine.com/ark"

// renderStatus draws the extension's page: the connection, the last key check, and the recent tasks.
func (p *Plugin) renderStatus(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	return p.statusView(p.uiLang(r)), nil
}

// uiLang is the language the page's caller reads, else the hub's.
func (p *Plugin) uiLang(r *ext.UIRequest) i18n.Lang {
	if r != nil {
		if l := i18n.Resolve(r.Locale); l != "" {
			return l
		}
	}
	return p.snapshot().lang
}

func (p *Plugin) statusView(l i18n.Lang) *wire.View {
	snap := p.snapshot()
	t := func(key string, args ...i18n.Args) string { return i18n.T(l, key, args...) }
	v := &wire.View{Title: t("title")}
	if snap.key == "" {
		v.Sections = []wire.Section{{Key: "setup", Items: []wire.Component{
			{Type: "text", Key: "need_key", Text: t("need_key_title"), Style: "title"},
			{Type: "text", Key: "need_key_text", Text: t("need_key_text")},
			{Type: "text", Key: "need_key_steps", Text: t("need_key_steps"), Style: "secondary"},
			{Type: "link", Key: "console", Title: t("console"), URL: consoleURL},
		}}}
		return v
	}
	connection := []wire.Component{
		{Type: "row", Key: "key", Title: t("key"), Value: t("key_set"), Badge: &wire.Badge{Text: t("ok"), Tone: "positive"}},
		{Type: "row", Key: "model", Title: t("model"), Value: snap.cfg.Model},
		{Type: "row", Key: "endpoint", Title: t("endpoint"), Value: hostOf(snap.base)},
		p.checkRow(l),
		{Type: "button", Key: "check", Title: t("check_button"), Action: &wire.Action{ID: "check"}},
	}
	if snap.cfgErr != nil {
		connection = append(connection, wire.Component{Type: "text", Key: "config_invalid",
			Text: i18n.T(l, "config_invalid", i18n.Args{"why": p.whyIn(l, snap.cfgErr)}), Style: "secondary"})
	}
	v.Sections = []wire.Section{{Key: "connection", Title: t("section_connection"), Items: connection}}
	v.Sections = append(v.Sections, p.historySection(l, snap.key))
	return v
}

// checkRow is the last key check.
func (p *Plugin) checkRow(l i18n.Lang) wire.Component {
	t := func(key string) string { return i18n.T(l, key) }
	row := wire.Component{Type: "row", Key: "check", Title: i18n.T(l, "check")}
	p.mu.Lock()
	check := p.check
	p.mu.Unlock()
	switch {
	case check == nil:
		row.Value = t("untested")
	case check.OK:
		row.Value = check.At.Local().Format("01-02 15:04")
		row.Badge = &wire.Badge{Text: t("ok"), Tone: "positive"}
	default:
		row.Value = check.At.Local().Format("01-02 15:04")
		row.Badge = &wire.Badge{Text: t("failed"), Tone: "danger"}
	}
	return row
}

// historySection is the recent tasks, newest first, and the refresh button.
func (p *Plugin) historySection(l i18n.Lang, key string) wire.Section {
	t := func(key string, args ...i18n.Args) string { return i18n.T(l, key, args...) }
	records := p.hist.list()
	section := wire.Section{Key: "history", Title: t("section_history"), Footer: t("footer")}
	if len(records) == 0 {
		section.Items = []wire.Component{{Type: "text", Key: "history_empty", Text: t("history_empty"), Style: "secondary"}}
		return section
	}
	for _, r := range records {
		prompt := clipText(r.Prompt, 60)
		if prompt == "" {
			prompt = t("no_prompt")
		}
		var ts string
		if !r.CreatedAt.IsZero() {
			ts = r.CreatedAt.Local().Format("01-02 15:04")
		}
		subtitle := strings.Join(nonEmpty(r.Model, ts), " · ")
		if r.Error != "" {
			subtitle += " · " + clipText(ark.Redact(r.Error, key), 120)
		}
		row := wire.Component{Type: "row", Key: "task:" + r.ID, Title: prompt, Subtitle: subtitle, Value: p.stateWordIn(l, r.State),
			Badge: stateBadge(l, r.State)}
		section.Items = append(section.Items, row)
		if r.State == ark.StateSucceeded && httpsLink(r.VideoURL) {
			section.Items = append(section.Items, wire.Component{Type: "link", Key: "video:" + r.ID, Title: t("open_video"), URL: r.VideoURL})
		}
	}
	section.Items = append(section.Items, wire.Component{Type: "button", Key: "refresh", Title: t("refresh_button"), Action: &wire.Action{ID: "refresh"}})
	return section
}

// stateWordIn is a state in language l (the page may read another language than the hub's).
func (p *Plugin) stateWordIn(l i18n.Lang, s ark.State) string { return i18n.T(l, stateKey(s)) }

func stateBadge(l i18n.Lang, s ark.State) *wire.Badge {
	switch s {
	case ark.StateSucceeded:
		return &wire.Badge{Text: i18n.T(l, "state_succeeded"), Tone: "positive"}
	case ark.StateFailed:
		return &wire.Badge{Text: i18n.T(l, "state_failed"), Tone: "danger"}
	}
	return nil
}

// statusAction answers the page's buttons: check the saved key, or read the unfinished tasks again.
func (p *Plugin) statusAction(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	l := p.uiLang(r)
	switch r.Action {
	case "check":
		return p.checkAction(ctx, l), nil
	case "refresh":
		p.refreshAction(ctx)
		return &wire.ActionResult{View: p.statusView(l)}, nil
	}
	return &wire.ActionResult{View: p.statusView(l)}, nil
}

// checkAction is the page's key check.
func (p *Plugin) checkAction(ctx context.Context, l i18n.Lang) *wire.ActionResult {
	snap := p.snapshot()
	client, err := p.clientFrom(snap)
	if err != nil {
		why := p.whyIn(l, err)
		if errors.Is(err, errNoKey) {
			why = i18n.T(l, "not_configured")
		}
		return &wire.ActionResult{View: p.statusView(l), Toast: i18n.T(l, "toast_check_failed", i18n.Args{"why": why})}
	}
	cctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	err = client.CheckKey(cctx)
	if ctx.Err() == nil {
		p.mu.Lock()
		if p.gen == snap.gen {
			p.check = &checkState{At: time.Now(), OK: err == nil}
		}
		p.mu.Unlock()
	}
	if err != nil {
		p.logf("key check failed: %v", err)
		return &wire.ActionResult{View: p.statusView(l), Toast: i18n.T(l, "toast_check_failed", i18n.Args{"why": p.serviceTextIn(l, err, snap.base)})}
	}
	p.logf("key check ok")
	return &wire.ActionResult{View: p.statusView(l), Toast: i18n.T(l, "toast_check_ok")}
}

// refreshAction reads every unfinished task the page keeps (at most refreshMost) and updates it.
func (p *Plugin) refreshAction(ctx context.Context) {
	snap := p.snapshot()
	client, err := p.clientFrom(snap)
	if err != nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	for _, r := range p.hist.unfinished(refreshMost) {
		if rctx.Err() != nil {
			break
		}
		task, err := client.GetTask(rctx, r.ID)
		if err != nil {
			continue
		}
		p.touchIn(snap.lang, task)
	}
}

// httpsLink says whether a link can go in a view (an absolute https URL with a non-empty hostname and no userinfo).
func httpsLink(raw string) bool {
	if raw == "" || !utf8.ValidString(raw) {
		return false
	}
	if strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.Hostname() != "" && u.User == nil
}

// nonEmpty is the strings that are not empty, in order.
func nonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}
