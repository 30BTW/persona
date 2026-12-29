package hubconn

// The picked Mac's display name. The package stores only the machine id in its configuration (the same
// config.machines[0] the built-in extension carried); the status words need the Mac's name ("<name> 上的「信息」"),
// which the hub's GET /api/v1/machines returns to an extension token granted the machines.read scope. The name is
// cached for ten minutes per id; on any failure — no URL/token, a transport error, a non-2xx answer, a body that
// does not decode or an id absent from the list — the id itself is used, so status text always has something to say.
// The response body is never logged: it carries the owner's computer inventory, and this program logs nothing.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/strictjson"
	"github.com/nwverse/persona/sdk/go/ext"
)

// machineNameTTL is how long a resolved name is reused before asking the hub again.
const (
	machineNameTTL      = 10 * time.Minute
	machinesMaxBodySize = 1 << 20 // 1 MiB
	machinesDrainLimit  = 4096
)

// SanitizeDisplayName removes control characters, line breaks (including U+2028 LINE SEPARATOR and U+2029
// PARAGRAPH SEPARATOR, which are not control characters), and Unicode bidirectional override/isolate format
// characters from an external display name, trimming surrounding whitespace.
func SanitizeDisplayName(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		if unicode.IsControl(r) || isBidiFormat(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(cleaned)
}

func isBidiFormat(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

func validateHubBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", errors.New("hub base URL is empty")
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.New("hub base URL contains invalid characters")
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("invalid hub base URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("hub base URL must use http or https")
	}
	if u.Host == "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("hub base URL must include a host")
	}
	if u.User != nil {
		return "", errors.New("hub base URL must not contain credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("hub base URL must not contain query or fragment")
	}
	return trimmed, nil
}

func validateBearerToken(raw string) (string, error) {
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return "", errors.New("hub token is empty")
	}
	for _, r := range tok {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", errors.New("hub token contains invalid characters")
		}
	}
	return tok, nil
}

func redactMachinesError(err error, token string) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		safeURL := redactURLString(urlErr.URL)
		inner := urlErr.Err
		msg := ""
		if inner != nil {
			msg = inner.Error()
		}
		if token != "" {
			msg = strings.ReplaceAll(msg, token, "[redacted]")
		}
		return fmt.Errorf("%s %q: %s", urlErr.Op, safeURL, msg)
	}
	if token != "" && strings.Contains(err.Error(), token) {
		return errors.New(strings.ReplaceAll(err.Error(), token, "[redacted]"))
	}
	return err
}

func redactURLString(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[redacted-url]"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// HTTPDoer is the subset of *http.Client the namer needs (tests inject an httptest client or a fake).
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// MachineNamer resolves machine ids to display names through the hub's machines API.
type MachineNamer struct {
	baseURL string
	token   string
	cfgErr  error
	doer    HTTPDoer
	now     func() time.Time

	mu    sync.Mutex
	cache map[string]machineNameEntry
}

type machineNameEntry struct {
	name string
	at   time.Time
}

// NamerOption configures a MachineNamer.
type NamerOption func(*MachineNamer)

// WithNamerHTTPClient replaces the HTTP client (tests). If an *http.Client is passed, it is shallow-cloned
// with ext.NoRedirectCheck so redirects can never replay the hub Bearer token.
func WithNamerHTTPClient(doer HTTPDoer) NamerOption {
	return func(n *MachineNamer) {
		if doer == nil {
			return
		}
		if hc, ok := doer.(*http.Client); ok {
			n.doer = ext.CloneNoRedirectClient(hc)
			return
		}
		n.doer = doer
	}
}

// WithNamerClock injects the clock (tests).
func WithNamerClock(now func() time.Time) NamerOption {
	return func(n *MachineNamer) {
		if now != nil {
			n.now = now
		}
	}
}

// NewMachineNamer builds the namer for the hub URL and scoped token delivered in initialize (or the environment,
// which the caller resolves before). An empty URL or token makes every Resolve fall back to the id without a request.
func NewMachineNamer(baseURL, token string, opts ...NamerOption) *MachineNamer {
	cleanURL, urlErr := validateHubBaseURL(baseURL)
	cleanTok, tokErr := validateBearerToken(token)
	var cfgErr error
	if urlErr != nil {
		cfgErr = urlErr
	} else if tokErr != nil {
		cfgErr = tokErr
	}
	n := &MachineNamer{
		baseURL: cleanURL,
		token:   cleanTok,
		cfgErr:  cfgErr,
		doer:    ext.NewSafeHTTPClient(10 * time.Second),
		now:     time.Now,
		cache:   map[string]machineNameEntry{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(n)
		}
	}
	return n
}

// Name returns the cached display name for id when a fresh entry exists, otherwise the id. It never performs I/O;
// Check calls Resolve first so the cache is warm for Status's account/via words.
func (n *MachineNamer) Name(id string) string {
	if id == "" {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if e, ok := n.cache[id]; ok && n.now().Sub(e.at) < machineNameTTL && e.name != "" {
		return e.name
	}
	return id
}

// Resolve asks the hub for the machine list, matches id and caches its name. Every failure falls back to id; the
// returned name is also what Name reports until the next refresh.
func (n *MachineNamer) Resolve(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	if name := n.cachedFresh(id); name != "" {
		return name
	}
	if n.cfgErr != nil || n.baseURL == "" || n.token == "" {
		return id
	}
	name, err := n.fetchName(ctx, id)
	if err != nil {
		return id
	}
	name = SanitizeDisplayName(name)
	if name == "" {
		return id
	}
	n.mu.Lock()
	n.cache[id] = machineNameEntry{name: name, at: n.now()}
	n.mu.Unlock()
	return name
}

func (n *MachineNamer) cachedFresh(id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if e, ok := n.cache[id]; ok && n.now().Sub(e.at) < machineNameTTL && e.name != "" {
		return e.name
	}
	return ""
}

// machinesResponse is the subset of GET /api/v1/machines the namer reads: {"machines":[{"id","name",…}]}.
type machinesResponse struct {
	Machines []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"machines"`
}

// fetchName asks the hub machines API once. It returns the matching display name; an empty name with a nil
// error means the id is absent from the list. Every transport, non-2xx (including an un-followed 3xx) or decode
// failure is returned as an error so callers and tests can see why the lookup failed. The error text carries
// only the status code or transport URL: the Bearer token lives in the request header and is never formatted
// into an error.
func (n *MachineNamer) fetchName(ctx context.Context, id string) (string, error) {
	if n.cfgErr != nil {
		return "", n.cfgErr
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.baseURL+"/api/v1/machines", nil)
	if err != nil {
		return "", redactMachinesError(err, n.token)
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set("Accept", "application/json")
	resp, err := n.doer.Do(req)
	if err != nil {
		return "", redactMachinesError(err, n.token)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, machinesDrainLimit))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("hub machines API returned status %d", resp.StatusCode)
	}
	raw, err := ext.ReadBounded(resp.Body, machinesMaxBodySize)
	if err != nil {
		return "", err
	}
	var list machinesResponse
	if err := strictjson.DecodeObject(raw, &list, strictjson.Options{
		MaxBytes:        machinesMaxBodySize,
		AllowUnknown:    true,
		AllowedTopLevel: []string{"machines"},
	}); err != nil {
		return "", err
	}
	for _, m := range list.Machines {
		if m.ID == id {
			return SanitizeDisplayName(m.Name), nil
		}
	}
	return "", nil
}
