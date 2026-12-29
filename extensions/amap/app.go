package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// toolBudget is how long one tool call may take; a route may need a few requests (each paced and timed out on its
// own).
var toolBudget = 25 * time.Second

// checkBudget is how long a settings check may take: the hub gives up after 10 seconds.
const checkBudget = 9 * time.Second

// consoleURL is where the user makes and copies a key.
const consoleURL = "https://console.amap.com/dev/key/app"

// keyGuide is how to put a working key in.
var keyGuide = []string{
	"打开高德开放平台的 控制台 › 应用管理 › 我的应用",
	"创建应用并添加 Key，服务平台选「Web服务」，不要开数字签名",
	"在 设置 › 扩展 › 高德地图 里填这把 Key",
}

var newSettingsCheckClient = ext.SettingsCheckClient

// app is the running extension.
type app struct {
	logf func(string, ...any)
	mu   sync.RWMutex
	gen  uint64

	client *client
	probe  bool          // check the key once at start (off in tests that count requests)
	tune   func(*client) // tests: point the client at a fake, change its clock

	placesMu     sync.Mutex
	usageSaveMu  sync.Mutex // serializes usage.json writes across client generations
	configPlaces []fixedPlace
	uiPlaces     []fixedPlace // saved on the page removed in 0.5.0 (places.json), read only
}

func newApp() *app {
	a := &app{logf: log.Printf, client: newClient("", "", log.Printf), probe: true}
	a.client.owner = a
	return a
}

// snapshot returns the client and lifecycle generation under one read lock.
// A request captures both, so a response from a replaced generation cannot
// write state or usage for the new credential.
func (a *app) snapshot() (*client, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.gen
}

func (a *app) currentClient() *client {
	cl, _ := a.snapshot()
	return cl
}

func (a *app) locale() string {
	cl, _ := a.snapshot()
	if cl == nil {
		return ""
	}
	return cl.locale
}

func (a *app) installClient(next *client) {
	a.mu.Lock()
	old := a.client
	a.gen++
	if next != nil {
		next.owner = a
		next.gen = a.gen
	}
	a.client = next
	a.mu.Unlock()

	// Close idle connections outside the app lock. In-flight requests finish
	// on their own, and their late side effects are ignored by generation.
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	if a == nil || in == nil {
		return nil, errors.New("missing initialization parameters")
	}
	key := strings.TrimSpace(in.Secrets[keySecret])
	dir := in.Info().DataDir
	if dir == "" {
		dir = os.Getenv("PERSONA_EXTENSION_DATA")
	}
	locale := in.Hub.Locale
	words := copyFor(locale)
	cfg, cfgErr := decodePlaceConfig(in.InitializeParams.Config)
	if cfgErr != nil {
		a.initPlaces(placeConfig{}, dir)
		empty := newClient("", dir, a.logf)
		empty.locale = locale
		a.installClient(empty)
		return nil, errors.New(localizedConfigError(locale, cfgErr))
	}
	if key != "" && !validAPIKey(key) {
		a.initPlaces(placeConfig{}, dir)
		empty := newClient("", dir, a.logf)
		empty.locale = locale
		a.installClient(empty)
		return nil, errors.New(words.keyInvalidInit)
	}

	cl := newClient(key, dir, a.logf)
	cl.locale = locale
	if a.tune != nil {
		a.tune(cl)
	}
	a.installClient(cl)
	a.initPlaces(cfg, dir)
	if key != "" && a.probe {
		// A key saved before the extension ever ran (its first settings) was not checked: try it once now, so a
		// wrong one shows in the status rather than at the first question.
		go func(cl *client) {
			probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			_, _ = cl.get(probeCtx, groupLBS, "/v3/geocode/geo", url.Values{"address": {checkAddress}}, 0)
		}(cl)
	}
	return nil, nil
}

// status answers connector.status from memory.
func (a *app) status() wire.ConnectorStatus {
	cl, _ := a.snapshot()
	if cl.key == "" {
		return wire.ConnectorStatus{State: wire.ConnectorStateNotConfigured, Error: "还没填高德 Key", Guide: keyGuide, GuideURL: consoleURL}
	}
	keyErr, lastOK, u := cl.state()
	if keyErr != nil {
		return wire.ConnectorStatus{State: wire.ConnectorStateError, Error: keyWords[keyErr.code], Guide: keyGuide, GuideURL: consoleURL}
	}
	return wire.ConnectorStatus{State: wire.ConnectorStateOk, Account: usageLine(u), LastSync: lastOK}
}

// usageLine is this month's counts and any group that is paused, in words.
func usageLine(u usage) string {
	var b strings.Builder
	b.WriteString("本月已用：")
	for i, g := range groups {
		if i > 0 {
			b.WriteString(" · ")
		}
		fmt.Fprintf(&b, "%s %d 次", g.label(), u.Counts[g])
	}
	var paused []group
	for g := range u.Blocked {
		paused = append(paused, g)
	}
	sort.Slice(paused, func(i, j int) bool { return paused[i] < paused[j] })
	for _, g := range paused {
		fmt.Fprintf(&b, "；%s额度已用完，%s 恢复", g.label(), u.Blocked[g].In(beijing).Format("01-02 15:04"))
	}
	return b.String()
}

// connector answers the connector namespace.
func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var p wire.ConnectorCallParams
	words := copyFor(a.locale())
	if err := decodeJSONObject(raw, maxJSONObjectBytes, &p, false); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: words.paramsInvalid}
	}
	if p.Contribution != "" && p.Contribution != connectorID {
		return nil, ext.NoContribution(p.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return wire.ConnectorTools{Tools: toolList()}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, toolBudget)
		defer cancel()
		res, err := a.callTool(ctx, p.Name, p.Args)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				err = errSlow
			}
			return nil, err
		}
		return res, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}

// settings answers settings.check: the hub asks before it saves a new key, and saves it only when AMap takes it. The
// check spends one geocoding request of the new key; nothing of it is cached or counted.
func (a *app) settings(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	var in wire.SettingsCheckParams
	cur, _ := a.snapshot()
	locale := ""
	if cur != nil {
		locale = cur.locale
	}
	words := copyFor(locale)
	if len(raw) > 0 {
		if err := decodeJSONObject(raw, maxJSONObjectBytes, &in, false); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: words.settingsInvalid}
		}
	}
	if err := validatePlaceConfigRaw(in.Config); err != nil {
		return map[string]any{"ok": false, "error": localizedConfigError(locale, err)}, nil
	}
	key := strings.TrimSpace(in.Secrets[keySecret])
	if key == "" {
		return map[string]any{"ok": true}, nil
	}
	if !validAPIKey(key) {
		return map[string]any{"ok": false, "error": words.keyInvalidSettings}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkBudget)
	defer cancel()

	if cur == nil {
		cur = newClient("", "", a.logf)
	}
	checkHTTP := cur.http
	if in.Proxy != "" {
		checkHTTP = newSettingsCheckClient(in)
		defer checkHTTP.CloseIdleConnections()
	}
	check := &client{
		base:      cur.base,
		key:       key,
		http:      checkHTTP,
		now:       cur.now,
		sleep:     cur.sleep,
		gap:       cur.gap,
		queueMost: cur.queueMost,
		retryWait: cur.retryWait,
		logf:      cur.logf,
		cache:     map[string]cached{},
		flights:   map[string]*flight{},
	}
	err := check.try(ctx, key)
	if err == nil {
		return map[string]any{"ok": true}, nil
	}
	var ae *amapError
	var msg string
	switch {
	case errors.As(err, &ae) && ae.kind() == kindKey:
		msg = keyWords[ae.code] + "。请在高德开放平台 控制台 › 应用管理 复制「Web服务」类型的 Key"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errSlow):
		msg = "高德没有及时回答，Key 没能试成，过一会儿再保存"
	default:
		msg = "Key 没能试成：" + err.Error()
	}
	return map[string]any{"ok": false, "error": redactSecrets(msg, key)}, nil
}

// clip cuts s to n runes.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
