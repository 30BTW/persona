// Package larkcli is the small, subprocess-only adapter for the official lark-cli.
// Credentials remain owned by lark-cli; this package only starts commands and decodes
// their JSON output (docs/plans/plan-lark-cli.md).
package larkcli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/osproc"
)

const loginTimeout = 10 * time.Minute

var loginReadyTimeout = 10 * time.Second

// Runner is the shared reading runner (extensions/lark/larkcli) with the host's errors, and with what only the host does:
// signing in and out, profiles, and sending.
type Runner struct {
	*cli.Runner
	profile string
}

// New creates a runner. An empty Bin means lark-cli on PATH (or in the login
// shell's PATH, matching the L1 assistant wrapper).
func New(cfg Config) *Runner {
	return &Runner{profile: cfg.Profile, Runner: cli.New(cli.Config{Bin: cfg.Bin, Profile: cfg.Profile, Timeout: cfg.Timeout, Now: cfg.Now, ResolveProfile: cfg.ResolveProfile}).Adapt(
		func(pid int) string { return osproc.Identify(pid).Start },
		windowsShell(),
		func(kind cli.ErrorKind, cause error) error { return cliError(ErrorKind(kind), cause) },
		func(result cli.Result) error {
			if classified := classifyFailure(result); classified != nil {
				return classified
			}
			return nil
		},
	)}
}

// windowsShell finds a command that only PowerShell's own lookup sees; nil elsewhere.
func windowsShell() func(string) (func(context.Context) *exec.Cmd, error) {
	if runtime.GOOS != "windows" {
		return nil
	}
	return func(bin string) (func(context.Context) *exec.Cmd, error) {
		ps, err := osproc.PersonaPowerShell()
		if err != nil {
			return nil, err
		}
		literal := "'" + strings.ReplaceAll(bin, "'", "''") + "'"
		return func(ctx context.Context) *exec.Cmd {
			cmd := exec.CommandContext(ctx, ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "(Get-Command -Name "+literal+" -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source")
			cmd.Env = osproc.PowerShellEnvironment(ps, os.Environ())
			return cmd
		}, nil
	}
}

// Profile returns the configured lark-cli profile name. It contains no
// credentials and is used only to make user-facing commands point at the same
// profile as the runner.
func (r *Runner) Profile() string {
	if r == nil {
		return ""
	}
	return r.profile
}

// signedOut reports a failure that ends what the cached status said.
func signedOut(err error) bool { return cli.SignedOut(cli.KindOf(err)) }

// port is the runner as the core's port has it (internal/cliport), whose values are the core's own.
type port struct{ *Runner }

// NewPort is a runner behind the core's port.
func NewPort(cfg Config) port { return port{New(cfg)} }

// AppID is the app the profile is bound to.
func (p port) AppID(ctx context.Context) (string, error) {
	auth, err := p.AuthStatus(ctx)
	return auth.AppID, err
}

func (p port) InspectDocument(ctx context.Context, link string) (cliwire.Document, error) {
	d, err := p.Runner.InspectDocument(ctx, link)
	return cliwire.Document{URL: d.URL, CanonicalURL: d.CanonicalURL, Token: d.Token, Type: string(d.Type), Title: d.Title}, err
}

// NewRunner is a compact constructor for callers that already have the three
// configuration values from lark.cli.
func NewRunner(bin, profile string, timeout time.Duration) *Runner {
	return New(Config{Bin: bin, Profile: profile, Timeout: timeout})
}

// CheckVersion rejects versions older than the pinned minimum.
func (r *Runner) CheckVersion(ctx context.Context) error {
	got, err := r.Version(ctx)
	if err != nil {
		return err
	}
	if cli.CompareVersion(got, MinimumVersion) < 0 {
		return &Error{Kind: KindUnsupportedVersion, Version: got, Minimum: MinimumVersion}
	}
	return nil
}

// ConfigShow reads the selected profile's app binding. It never returns the
// app secret or any other credential material.
func (r *Runner) ConfigShow(ctx context.Context) (ConfigInfo, error) {
	out, err := r.Execute(ctx, []string{"config", "show"}, cli.OutputRaw)
	if err != nil {
		return ConfigInfo{}, err
	}
	return parseConfigInfo(out), nil
}

// InitProfile creates or updates a named profile. The secret is written only
// to stdin; it is never put in argv, an error, or a log.
func (r *Runner) InitProfile(ctx context.Context, name, appID, secret, domain string) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(appID) == "" || secret == "" {
		return errors.New("lark-cli profile initialization needs a name, app id and secret")
	}
	args := []string{"config", "init", "--name", name, "--app-id", appID, "--app-secret-stdin", "--brand", larkauth.CLIBrand(domain)}
	_, err := r.ExecuteInput(ctx, args, cli.OutputRaw, "", []byte(secret))
	r.InvalidateAuth()
	return err
}

// RemoveProfile removes the named profile (lark-cli profile remove), with the app secret and logins lark-cli keeps
// for it. lark-cli refuses to remove its only profile.
func (r *Runner) RemoveProfile(ctx context.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("lark-cli profile removal needs a name")
	}
	_, err := r.ExecuteNoProfile(ctx, []string{"profile", "remove", name}, cli.OutputRaw)
	r.InvalidateAuth()
	return err
}

// AuthLogout signs the selected profile out. lark-cli owns the credential
// store; this method only asks it to remove the login.
func (r *Runner) AuthLogout(ctx context.Context) error {
	_, err := r.Execute(ctx, []string{"auth", "logout"}, cli.OutputRaw)
	r.InvalidateAuth()
	return err
}

// LoginInfo is the device-flow link printed by lark-cli auth login.
type LoginInfo struct {
	URL      string
	UserCode string
}

// LoginProcess is a blocking lark-cli auth login process. lark-cli itself
// performs the device-flow polling; Persona only exposes its link and watches
// the process until it exits.
type LoginProcess struct {
	mu          sync.Mutex
	info        LoginInfo
	err         error
	ready       chan struct{}
	done        chan struct{}
	cancel      context.CancelFunc
	once        sync.Once
	extraScopes []string
}

// StartLogin starts the connector's least-privilege `auth login --scope`
// request without --no-wait. The command
// has its own ten-minute lifetime so the HTTP request that began the login may
// finish while the process continues in the background.
func (r *Runner) StartLogin(ctx context.Context) (*LoginProcess, error) {
	return r.StartLoginWithScopes(ctx, nil)
}

// StartLoginWithScopes starts `auth login --scope` requesting ReadAsMeScopes
// plus any allowlisted incremental scopes in extraScopes. Any unknown or
// malformed scope fails closed with ErrDisallowedLoginScope before starting a
// subprocess.
func (r *Runner) StartLoginWithScopes(ctx context.Context, extraScopes []string) (*LoginProcess, error) {
	validatedExtra, err := NormalizeIncrementalScopes(extraScopes)
	if err != nil {
		return nil, err
	}
	scopes, err := ResolveLoginScopes(validatedExtra)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, &Error{Kind: KindNotInstalled}
	}
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return nil, err
	}
	bin, err := r.Binary(ctx)
	if err != nil {
		return nil, err
	}
	r.InvalidateAuth()
	loginCtx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	p := &LoginProcess{
		ready:       make(chan struct{}),
		done:        make(chan struct{}),
		cancel:      cancel,
		extraScopes: validatedExtra,
	}
	argv := cli.ProfileArgs(profile, []string{"auth", "login", "--scope", strings.Join(scopes, " ")})
	wait, err := r.Command(bin, argv, nil).StartLogin(loginCtx, p.line)
	if err != nil {
		cancel()
		return nil, cliError(KindOther, err)
	}
	go func() {
		err := wait()
		p.mu.Lock()
		if loginCtx.Err() == context.DeadlineExceeded {
			p.err = &Error{Kind: KindTimeout}
		} else if err != nil && loginCtx.Err() == nil {
			p.err = cliError(KindOther, err)
		}
		p.mu.Unlock()
		cancel()
		r.InvalidateAuth()
		close(p.done)
	}()
	// The URL is normally printed immediately. A short independent wait keeps
	// a malformed or very old CLI from making the request hang forever.
	timer := time.NewTimer(loginReadyTimeout)
	defer timer.Stop()
	select {
	case <-p.ready:
		return p, nil
	case <-p.done:
		select {
		case <-p.ready:
			return p, nil
		default:
			return p, p.startError()
		}
	case <-ctx.Done():
		p.Cancel()
		<-p.done
		return nil, cliError(KindTimeout, ctx.Err())
	case <-timer.C:
		p.Cancel()
		<-p.done
		return nil, &Error{Kind: KindTimeout}
	}
}

// Profiles reads the named lark-cli profiles without returning secrets. The
// profile list command emits JSON by default, so no output-format flag is
// needed (and older CLI releases reject one).
func (r *Runner) Profiles(ctx context.Context) ([]Profile, error) {
	out, err := r.ExecuteNoProfile(ctx, []string{"profile", "list"}, cli.OutputRaw)
	if err != nil {
		return nil, err
	}
	var raw []profileWire
	if err := json.Unmarshal(out, &raw); err != nil {
		var envelope struct {
			Profiles []profileWire `json:"profiles"`
		}
		if err := json.Unmarshal(out, &envelope); err != nil {
			return nil, cliError(KindOther, errors.New("invalid profile list JSON"))
		}
		raw = envelope.Profiles
	}
	profiles := make([]Profile, 0, len(raw))
	for _, p := range raw {
		name := strings.TrimSpace(cmp.Or(p.Name, p.NameSnake))
		if name == "" {
			continue
		}
		profiles = append(profiles, Profile{
			Name:        name,
			AppID:       strings.TrimSpace(cmp.Or(p.AppID, p.AppIDSnake)),
			Brand:       strings.TrimSpace(p.Brand),
			User:        strings.TrimSpace(cmp.Or(p.User, p.UserSnake)),
			TokenStatus: strings.TrimSpace(cmp.Or(p.TokenStatus, p.TokenStatusSnake)),
			Active:      p.Active,
		})
	}
	return profiles, nil
}

type profileWire struct {
	Name             string `json:"name"`
	NameSnake        string `json:"profile_name"`
	AppID            string `json:"appId"`
	AppIDSnake       string `json:"app_id"`
	Brand            string `json:"brand"`
	User             string `json:"user"`
	UserSnake        string `json:"user_name"`
	TokenStatus      string `json:"tokenStatus"`
	TokenStatusSnake string `json:"token_status"`
	Active           bool   `json:"active"`
}

func (p *LoginProcess) line(line string) {
	if info, ok := parseLoginInfo(line); ok {
		p.mu.Lock()
		if p.info.URL == "" {
			p.info = info
			p.once.Do(func() { close(p.ready) })
		}
		p.mu.Unlock()
	}
}

func (p *LoginProcess) startError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	return errors.New("lark-cli did not provide a device verification link")
}

// Info returns the URL and user code after StartLogin has observed them.
func (p *LoginProcess) Info() LoginInfo {
	if p == nil {
		return LoginInfo{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.info
}

// ExtraScopes returns a copy of the validated incremental scopes requested by
// this login process.
func (p *LoginProcess) ExtraScopes() []string {
	if p == nil || len(p.extraScopes) == 0 {
		return nil
	}
	return slices.Clone(p.extraScopes)
}

// Poll reports whether the process exited. It never returns command output.
func (p *LoginProcess) Poll() (bool, error) {
	if p == nil {
		return true, errors.New("no lark-cli login process")
	}
	select {
	case <-p.done:
		p.mu.Lock()
		err := p.err
		p.mu.Unlock()
		return true, err
	default:
		return false, nil
	}
}

// Cancel stops the process and is safe to call more than once.
func (p *LoginProcess) Cancel() {
	if p != nil && p.cancel != nil {
		p.cancel()
	}
}

// ListChats calls the recent chat shortcut. It includes both group and direct
// chats and asks the CLI for newest activity first.
func (r *Runner) ListChats(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	out, err := r.Execute(ctx, []string{"im", "+chat-list", "--types", "p2p,group", "--sort", "active_time", "--page-size", fmt.Sprint(limit)}, cli.OutputJSON)
	if err != nil {
		return ChatList{}, err
	}
	var page ChatList
	if err := cli.DecodeData(out, &page); err != nil {
		return ChatList{}, cliError(KindOther, errors.New("invalid chat list JSON"))
	}
	return page, nil
}

// ListChatsAtMe finds chats with a message mentioning the user and normalizes
// the message results to the same chat list shape as ListChats.
func (r *Runner) ListChatsAtMe(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	page, err := r.SearchMessages(ctx, "", SearchOptions{AtMe: true, Limit: limit})
	if err != nil {
		return ChatList{}, err
	}
	return ChatListFromMessages(page.Messages, limit), nil
}

// ChatListFromMessages keeps one row per conversation while preserving the
// first result's activity order.
func ChatListFromMessages(messages []Message, limit int) ChatList {
	seen := map[string]bool{}
	out := ChatList{}
	for _, message := range messages {
		if message.ChatID == "" || seen[message.ChatID] {
			continue
		}
		seen[message.ChatID] = true
		out.Chats = append(out.Chats, Chat{ChatID: message.ChatID, Name: message.ChatName, ChatType: message.ChatType, ChatMode: message.ChatMode, IsGroup: message.IsGroup})
		if len(out.Chats) == limit {
			break
		}
	}
	out.Total = len(out.Chats)
	return out
}

// GetChatAs reads one chat's metadata (`im chats get`) under an explicit
// identity ("bot" or "user") with a short bounded cache for definitive outcomes
// (success and KindBotNotInChat) so repeated outbound prepares do not hammer
// lark-cli.
func (r *Runner) GetChatAs(ctx context.Context, identity, chatID string) (Chat, error) {
	if r == nil {
		return Chat{}, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return Chat{}, ErrInvalidIdentity
	}
	if !ValidChatID(chatID) {
		return Chat{}, ErrInvalidChatID
	}
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return Chat{}, err
	}
	key := cli.NewChatKey(profile, identity, chatID)
	return cli.ReadChat(ctx, r.Cache(), key, func() (Chat, error) {
		out, err := r.ExecuteProfile(ctx, profile, []string{"im", "chats", "get", "--chat-id=" + chatID}, cli.OutputJSON, identity, nil)
		if err != nil {
			return Chat{}, err
		}
		switch cli.CheckEnvelope(out) {
		case cli.EnvelopeInvalid:
			return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
		case cli.EnvelopeFailed:
			classified := classifyFailure(cli.Captured(out, nil))
			if classified == nil {
				classified = cliError(KindOther, errors.New("chat query failed"))
			}
			if identity == "user" && signedOut(classified) {
				r.InvalidateAuth()
			}
			return Chat{}, classified
		}
		var chat Chat
		if err := cli.DecodeData(out, &chat); err != nil {
			return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
		}
		if identity == "bot" {
			switch cli.ClassifyBotChatJSON(out) {
			case cli.BotChatNotInChat:
				return Chat{}, &Error{Kind: KindBotNotInChat}
			case cli.BotChatEmpty:
				return Chat{}, cliError(KindOther, errors.New("incomplete chat JSON"))
			case cli.BotChatInvalid:
				return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
			}
		}
		chat.ChatID = chatID
		return chat, nil
	}, func(err error) bool { return identity == "bot" && KindOf(err) == KindBotNotInChat })
}

// GetChatInviteMetaAsUser reads live group metadata for an exact `oc_...` chat
// via `im chats get --chat-id=<id> --user-id-type=open_id --as user` so callers
// can evaluate fail-closed bot-invite eligibility without stale cache.
func (r *Runner) GetChatInviteMetaAsUser(ctx context.Context, chatID string) (cli.ChatInviteMeta, error) {
	if r == nil {
		return cli.ChatInviteMeta{}, &Error{Kind: KindNotInstalled}
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return cli.ChatInviteMeta{}, ErrInvalidChatID
	}
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return cli.ChatInviteMeta{}, err
	}
	args := []string{"im", "chats", "get", "--chat-id=" + chatID, "--user-id-type=open_id"}
	out, err := r.ExecuteProfile(ctx, profile, args, cli.OutputJSON, "user", nil)
	if err != nil {
		return cli.ChatInviteMeta{}, err
	}
	switch cli.CheckEnvelope(out) {
	case cli.EnvelopeInvalid:
		return cli.ChatInviteMeta{}, cliError(KindOther, errors.New("invalid chat JSON"))
	case cli.EnvelopeFailed:
		classified := classifyFailure(cli.Captured(out, nil))
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat query failed"))
		}
		if signedOut(classified) {
			r.InvalidateAuth()
		}
		return cli.ChatInviteMeta{}, classified
	}
	meta, err := cli.DecodeChatInviteMeta(out)
	if err != nil {
		return cli.ChatInviteMeta{}, cliError(KindOther, err)
	}
	return meta, nil
}

// AddChatBotAsUser adds the bound bot appID to an exact `oc_...` group/topic
// chat through official `lark-cli im chat.members create --as user`. Callers
// must only invoke this after explicit user approval of a bot_invite option.
func (r *Runner) AddChatBotAsUser(ctx context.Context, chatID, appID string) error {
	if r == nil {
		return &Error{Kind: KindNotInstalled}
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return ErrInvalidChatID
	}
	appID = strings.TrimSpace(appID)
	if !cli.ValidAppID(appID) {
		return ErrInvalidAppID
	}
	payload, err := cli.BuildBotInvitePayload(appID)
	if err != nil {
		return ErrInvalidAppID
	}
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return err
	}
	args := []string{
		"im", "chat.members", "create",
		"--chat-id=" + chatID,
		"--member-id-type=app_id",
		"--succeed-type=2",
		"--data", string(payload),
	}
	out, err := r.ExecuteProfile(ctx, profile, args, cli.OutputJSON, "user", nil)
	if err != nil {
		return err
	}
	switch cli.ParseBotInviteResponse(out) {
	case cli.BotInviteOK:
		return nil
	case cli.BotInviteEnvelopeError:
		classified := classifyFailure(cli.Captured(out, nil))
		if classified == nil {
			classified = cliError(KindOther, ErrBotInviteRejected)
		}
		if signedOut(classified) {
			r.InvalidateAuth()
		}
		return classified
	case cli.BotInvitePendingApproval:
		return ErrBotInvitePendingApproval
	default:
		return ErrBotInviteRejected
	}
}

// ChatBotOpenIDsAs reads the bot open_ids currently in an exact `oc_...` chat
// via read-only `im chat.members bots --chat-id=<id> --as <identity>`.
// It returns an error when the response omits items, reports has_more, or
// contains an unparseable bot_id so callers never falsely conclude a bot is
// absent from an incomplete payload.
func (r *Runner) ChatBotOpenIDsAs(ctx context.Context, identity, chatID string) ([]string, error) {
	if r == nil {
		return nil, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return nil, ErrInvalidIdentity
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return nil, ErrInvalidChatID
	}
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return nil, err
	}
	out, err := r.ExecuteProfile(ctx, profile, []string{"im", "chat.members", "bots", "--chat-id=" + chatID}, cli.OutputJSON, identity, nil)
	if err != nil {
		return nil, err
	}
	switch cli.CheckEnvelope(out) {
	case cli.EnvelopeInvalid:
		return nil, cliError(KindOther, errors.New("invalid chat bots JSON"))
	case cli.EnvelopeFailed:
		classified := classifyFailure(cli.Captured(out, nil))
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat bots query failed"))
		}
		if identity == "user" && signedOut(classified) {
			r.InvalidateAuth()
		}
		return nil, classified
	}
	bots, err := cli.ParseChatBotOpenIDs(out)
	if err != nil {
		return nil, cliError(KindOther, err)
	}
	return bots, nil
}

const (
	chatMembersPageLimit = 10
	chatMembersTimeout   = 8 * time.Second
)

// ValidOpenID reports whether id is a strict Lark Open Platform open_id
// ("ou_" followed by 1..125 ASCII letters, digits, underscores, or hyphens,
// with no leading or trailing whitespace).
func ValidOpenID(id string) bool {
	return formats.ValidOpenID(id)
}

// ListChatMembersAs reads the member roster (`users[]` and `bots[]`) of an
// exact `oc_...` chat under the explicit identity ("bot" or "user") using
// read-only `im +chat-members-list --member-id-type open_id --page-all`.
// Results are cached briefly per (profile, identity, chatID); identities never
// share cache entries and errors are never cached.
func (r *Runner) ListChatMembersAs(ctx context.Context, identity, chatID string) (ChatMembers, error) {
	if r == nil {
		return ChatMembers{}, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return ChatMembers{}, ErrInvalidIdentity
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return ChatMembers{}, ErrInvalidChatID
	}
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return ChatMembers{}, err
	}
	key := cli.NewChatKey(profile, identity, chatID)
	members, err := cli.ReadMembers(ctx, r.Cache(), key, func(loadCtx context.Context) (ChatMembers, error) {
		lookupCtx, cancel := context.WithTimeout(loadCtx, chatMembersTimeout)
		defer cancel()
		args := []string{
			"im", "+chat-members-list",
			"--chat-id", chatID,
			"--member-id-type", "open_id",
			"--page-all",
			"--page-limit", strconv.Itoa(chatMembersPageLimit),
			"--page-delay", "0",
		}
		out, execErr := r.ExecuteProfile(lookupCtx, profile, args, cli.OutputJSON, identity, nil)
		if execErr != nil {
			return ChatMembers{}, execErr
		}
		members, parseErr := parseChatMembersOutput(out, chatID)
		if parseErr != nil {
			if identity == "user" && signedOut(parseErr) {
				r.InvalidateAuth()
			}
			return ChatMembers{}, parseErr
		}
		return members, nil
	})
	if err != nil {
		return ChatMembers{}, r.CacheError(err)
	}
	// The cache owns the slices. Each reader gets an independent copy.
	members.Users = slices.Clone(members.Users)
	members.Bots = slices.Clone(members.Bots)
	members.Truncations = slices.Clone(members.Truncations)
	return members, nil
}

func parseChatMembersOutput(out []byte, chatID string) (ChatMembers, error) {
	trimmed := bytes.TrimSpace(out)
	switch cli.CheckEnvelope(trimmed) {
	case cli.EnvelopeInvalid:
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	case cli.EnvelopeFailed:
		classified := classifyFailure(cli.Captured(trimmed, nil))
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat members query failed"))
		}
		return ChatMembers{}, classified
	}
	type rawChatMember struct {
		MemberID  string `json:"member_id"`
		OpenID    string `json:"open_id"`
		Name      string `json:"name"`
		AppID     string `json:"app_id"`
		TenantKey string `json:"tenant_key"`
	}
	var raw struct {
		ChatID      string                 `json:"chat_id"`
		Users       *[]rawChatMember       `json:"users"`
		Bots        *[]rawChatMember       `json:"bots"`
		UserTotal   int                    `json:"user_total"`
		BotTotal    int                    `json:"bot_total"`
		Truncations []ChatMemberTruncation `json:"truncations"`
		HasMore     bool                   `json:"has_more"`
	}
	if err := cli.DecodeData(trimmed, &raw); err != nil {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	if raw.Users == nil && raw.Bots == nil {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	if raw.ChatID != "" && raw.ChatID != chatID {
		return ChatMembers{}, cliError(KindOther, errors.New("chat members chat_id mismatch"))
	}
	extractOpenID := func(m rawChatMember) string {
		if ValidOpenID(m.MemberID) {
			return m.MemberID
		}
		if ValidOpenID(m.OpenID) {
			return m.OpenID
		}
		return ""
	}
	var users []ChatMember
	if raw.Users != nil {
		users = make([]ChatMember, 0, len(*raw.Users))
		for _, m := range *raw.Users {
			users = append(users, ChatMember{
				OpenID:    MemberOpenID(extractOpenID(m)),
				Name:      strings.TrimSpace(m.Name),
				TenantKey: strings.TrimSpace(m.TenantKey),
				IsBot:     false,
			})
		}
	}
	var bots []ChatMember
	if raw.Bots != nil {
		bots = make([]ChatMember, 0, len(*raw.Bots))
		for _, m := range *raw.Bots {
			bots = append(bots, ChatMember{
				OpenID: MemberOpenID(extractOpenID(m)),
				Name:   strings.TrimSpace(m.Name),
				AppID:  BotAppID(strings.TrimSpace(m.AppID)),
				IsBot:  true,
			})
		}
	}
	incomplete := raw.HasMore || len(raw.Truncations) > 0 ||
		raw.UserTotal < 0 || raw.BotTotal < 0 ||
		(raw.UserTotal > 0 && len(users) < raw.UserTotal) ||
		(raw.BotTotal > 0 && len(bots) < raw.BotTotal)
	return ChatMembers{
		ChatID:      MemberChatID(chatID),
		Users:       users,
		Bots:        bots,
		UserTotal:   raw.UserTotal,
		BotTotal:    raw.BotTotal,
		Truncations: slices.Clone(raw.Truncations),
		HasMore:     raw.HasMore,
		Incomplete:  incomplete,
	}, nil
}

// MessageChatIDAs looks up the chat_id that owns messageID via read-only
// `im +messages-mget` under the explicit identity ("bot" or "user").
// Returns ("", false, nil) when the command returned a valid response without
// messageID or explicitly reported the message as not found.
// Returns an error wrapping ErrMessageReadScopeMissing ONLY when Feishu/lark-cli
// explicitly reports a missing OAuth scope (never on generic forbidden or
// not_found errors).
func (r *Runner) MessageChatIDAs(ctx context.Context, identity, messageID string) (string, bool, error) {
	msg, found, err := r.MessageAs(ctx, identity, messageID)
	if err != nil || !found {
		return "", false, err
	}
	return msg.ChatID, true, nil
}

// MessageAs looks up one message by ID via read-only `im +messages-mget` under
// the explicit identity ("bot" or "user"). Returns (Message{}, false, nil) when
// the command returned a valid response without messageID or explicitly reported
// the message as not found.
// Returns an error wrapping ErrMessageReadScopeMissing ONLY when Feishu/lark-cli
// explicitly reports a missing OAuth scope (never on generic forbidden or
// not_found errors).
func (r *Runner) MessageAs(ctx context.Context, identity, messageID string) (Message, bool, error) {
	if r == nil {
		return Message{}, false, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return Message{}, false, ErrInvalidIdentity
	}
	if !ValidMessageID(messageID) {
		return Message{}, false, ErrInvalidMessageID
	}
	res, err := r.runCommand(ctx, []string{"im", "+messages-mget", "--message-ids", messageID, "--no-reactions"}, identity)
	if err != nil {
		if !res.Started() {
			var cliErr *Error
			if errors.As(err, &cliErr) && cliErr.Kind != KindOther {
				return Message{}, false, err
			}
			return Message{}, false, cliError(KindOther, errors.New("could not start lark-cli"))
		}
		if KindOf(err) == KindTimeout {
			return Message{}, false, err
		}
		notFound, cerr := classifyMessageLookupFailure(res)
		if notFound {
			return Message{}, false, nil
		}
		if cerr != nil {
			if identity == "user" && signedOut(cerr) {
				r.InvalidateAuth()
			}
			return Message{}, false, cerr
		}
		return Message{}, false, cliError(KindOther, errors.New("message query failed"))
	}
	if res.Truncated() {
		return Message{}, false, cliError(KindOther, errors.New("message query output truncated"))
	}
	out := bytes.TrimSpace(res.Stdout())
	switch cli.CheckEnvelope(out) {
	case cli.EnvelopeInvalid:
		return Message{}, false, cliError(KindOther, errors.New("invalid message JSON"))
	case cli.EnvelopeFailed:
		notFound, cerr := classifyMessageLookupFailure(cli.Captured(out, nil))
		if notFound {
			return Message{}, false, nil
		}
		if cerr != nil {
			if identity == "user" && signedOut(cerr) {
				r.InvalidateAuth()
			}
			return Message{}, false, cerr
		}
		return Message{}, false, cliError(KindOther, errors.New("message query failed"))
	}
	var page MessagePage
	if err := cli.DecodeData(out, &page); err == nil {
		for _, m := range page.Messages {
			if m.MessageID == messageID {
				cid := strings.TrimSpace(m.ChatID)
				if ValidChatID(cid) {
					m.ChatID = cid
					return m, true, nil
				}
			}
		}
	}
	var raw struct {
		Items []Message `json:"items"`
	}
	if err := cli.DecodeData(out, &raw); err == nil {
		for _, item := range raw.Items {
			if item.MessageID == messageID {
				cid := strings.TrimSpace(item.ChatID)
				if ValidChatID(cid) {
					item.ChatID = cid
					return item, true, nil
				}
			}
		}
	}
	return Message{}, false, nil
}

// Search runs the lark_search kind mappings that are safe and read-only in L2.
// Message search is typed; the other supported kinds are returned as the CLI's
// normalized JSON data because their schemas belong to later connector steps.
func (r *Runner) Search(ctx context.Context, kind, query string) (json.RawMessage, error) {
	return r.SearchLimit(ctx, kind, query, 0)
}

// SearchLimit bounds the requested search page. A nonpositive limit preserves
// the CLI's default page size; message search retains its existing default.
func (r *Runner) SearchLimit(ctx context.Context, kind, query string, limit int) (json.RawMessage, error) {
	var args []string
	maximum := 0
	switch kind {
	case "", "messages":
		page, err := r.SearchMessages(ctx, query, SearchOptions{Limit: limit})
		if err != nil {
			return nil, err
		}
		return json.Marshal(page)
	case "chats":
		args = []string{"im", "+chat-search", "--query", query}
		maximum = 50
	case "docs":
		args = []string{"drive", "+search", "--query", query}
		maximum = 20
	case "people":
		args = []string{"contact", "+search-user", "--query", query}
		maximum = 30
	default:
		return nil, fmt.Errorf("unknown search kind %q", kind)
	}
	if limit > 0 {
		if limit > maximum {
			limit = maximum
		}
		args = append(args, "--page-size", fmt.Sprint(limit))
	}
	return r.rawSearch(ctx, args)
}

// SendText sends a message as the bot identity. Structured Markdown renders as
// a borderless Feishu Card JSON 2.0 payload when it fits within the card byte
// budget; ordinary chat messages and oversized payloads send as plain text. The
// idempotency key is optional and is passed through to lark-cli when supplied.
func (r *Runner) SendText(ctx context.Context, chatID, text, idempotencyKey string) (json.RawMessage, error) {
	return r.SendTextAs(ctx, "bot", chatID, text, idempotencyKey)
}

func (r *Runner) SendTextAs(ctx context.Context, identity, chatID, text, idempotencyKey string) (json.RawMessage, error) {
	if identity != "bot" && identity != "user" {
		return nil, errors.New("unsupported message sender identity")
	}
	if strings.TrimSpace(chatID) == "" {
		return nil, errors.New("chat_id is required")
	}
	if text == "" {
		return nil, errors.New("text is required")
	}
	msgType, content, err := marshalOutboundMessage(identity, text)
	if err != nil {
		return nil, err
	}
	args := []string{"im", "+messages-send", "--chat-id", chatID, "--msg-type", msgType, "--content", content}
	if idempotencyKey != "" {
		args = append(args, "--idempotency-key", idempotencyKey)
	}
	out, err := r.RunAs(ctx, identity, args...)
	if err != nil {
		return nil, err
	}
	if err := r.checkSendEnvelope(identity, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ReplyText replies to a known message as the bot identity. Structured Markdown
// renders as a borderless Feishu Card JSON 2.0 payload when it fits within the
// card byte budget; ordinary replies and oversized payloads send as plain text.
// The caller may ask for a topic reply; normal Inbox replies keep the source
// message's topic.
func (r *Runner) ReplyText(ctx context.Context, messageID, text, idempotencyKey string, inThread bool) (json.RawMessage, error) {
	return r.ReplyTextAs(ctx, "bot", messageID, text, idempotencyKey, inThread)
}

func (r *Runner) ReplyTextAs(ctx context.Context, identity, messageID, text, idempotencyKey string, inThread bool) (json.RawMessage, error) {
	if identity != "bot" && identity != "user" {
		return nil, errors.New("unsupported message sender identity")
	}
	if strings.TrimSpace(messageID) == "" {
		return nil, errors.New("message_id is required")
	}
	if text == "" {
		return nil, errors.New("text is required")
	}
	msgType, content, err := marshalOutboundMessage(identity, text)
	if err != nil {
		return nil, err
	}
	args := []string{"im", "+messages-reply", "--message-id", messageID, "--msg-type", msgType, "--content", content}
	if idempotencyKey != "" {
		args = append(args, "--idempotency-key", idempotencyKey)
	}
	if inThread {
		args = append(args, "--reply-in-thread")
	}
	out, err := r.RunAs(ctx, identity, args...)
	if err != nil {
		return nil, err
	}
	if err := r.checkSendEnvelope(identity, out); err != nil {
		return nil, err
	}
	return out, nil
}

// checkSendEnvelope rejects exit-0 lark-cli send/reply responses whose JSON
// envelope reports a failure or is malformed so callers never record failed
// deliveries as sent.
func (r *Runner) checkSendEnvelope(identity string, out []byte) error {
	switch cli.CheckEnvelope(out) {
	case cli.EnvelopeInvalid:
		return cliError(KindOther, errors.New("invalid send response JSON"))
	case cli.EnvelopeFailed:
		classified := classifyFailure(cli.Captured(out, nil))
		if classified == nil {
			classified = cliError(KindOther, errors.New("message send failed"))
		}
		if identity == "user" && signedOut(classified) {
			r.InvalidateAuth()
		}
		return classified
	default:
		return nil
	}
}

const (
	maxMessageIDLen = 200
	maxChatIDLen    = 200
)

// Safe, secret-free errors returned by DeleteMessageAs, GetChatAs, MessageChatIDAs, and AddChatBotAsUser.
var (
	ErrInvalidMessageID         = errors.New("invalid lark message id")
	ErrInvalidChatID            = errors.New("invalid lark chat id")
	ErrInvalidAppID             = errors.New("invalid lark app id")
	ErrInvalidIdentity          = errors.New("unsupported message sender identity")
	ErrMessageReadScopeMissing  = errors.New("missing lark message read scope")
	ErrBotInvitePendingApproval = errors.New("bot invite requires group owner approval")
	ErrBotInviteRejected        = errors.New("lark-cli refused to add bot to chat")
	ErrDeleteNotRecallable      = errors.New("message cannot be recalled")
	ErrDeleteRefused            = errors.New("lark-cli refused to recall message")
	ErrDeleteStartFailed        = errors.New("could not start lark-cli")
	ErrDeleteOutcomeUnknown     = errors.New("could not confirm whether the message was recalled")
)

// ValidChatID reports whether id is a safe, non-empty Lark chat id matching
// [A-Za-z0-9][A-Za-z0-9_-]* within maxChatIDLen bytes, rejecting flag,
// whitespace, path, or control-character injection.
func ValidChatID(id string) bool { return cli.ValidChatID(id) }

// ValidMessageID reports whether id is a safe, non-empty Lark message id
// suitable for passing to lark-cli without flag, path, or control-character
// injection.
func ValidMessageID(id string) bool { return cli.ValidMessageID(id) }

// SentMessageID extracts a validated message_id from lark-cli's JSON response
// for +messages-send or +messages-reply (either top-level or nested under data
// or data.message). Returns "" when absent, invalid, or an error envelope.
func SentMessageID(raw json.RawMessage) string { return cli.ExtractSentMessageID(raw) }

// DeleteMessageAs recalls a sent message through `lark-cli im messages delete`
// using the explicit identity ("bot" or "user").
// Callers must only invoke this after explicit user confirmation.
func (r *Runner) DeleteMessageAs(ctx context.Context, identity, messageID string) error {
	if r == nil {
		return &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return ErrInvalidIdentity
	}
	if !ValidMessageID(messageID) {
		return ErrInvalidMessageID
	}
	args := []string{"im", "messages", "delete", "--message-id=" + messageID, "--yes"}
	res, err := r.runCommand(ctx, args, identity)
	if err != nil {
		if !res.Started() {
			var cliErr *Error
			if errors.As(err, &cliErr) && cliErr.Kind != KindOther {
				return err
			}
			return ErrDeleteStartFailed
		}
		if KindOf(err) == KindTimeout {
			return err
		}
		alreadyGone, cerr := classifyDeleteFailure(res)
		if alreadyGone {
			return nil
		}
		if cerr != nil {
			if signedOut(cerr) {
				r.InvalidateAuth()
			}
			return cerr
		}
		return ErrDeleteOutcomeUnknown
	}
	if res.Truncated() {
		return ErrDeleteOutcomeUnknown
	}
	trimmed := bytes.TrimSpace(res.Stdout())
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ErrDeleteOutcomeUnknown
	}
	var env struct {
		OK     *bool           `json:"ok"`
		Code   json.RawMessage `json:"code"`
		Error  json.RawMessage `json:"error"`
		DryRun bool            `json:"dry_run"`
	}
	if json.Unmarshal(trimmed, &env) != nil {
		return ErrDeleteOutcomeUnknown
	}
	code := cli.ErrorCode(env.Code)
	failed := (env.OK != nil && !*env.OK) || cli.HasJSONError(env.Error) || (code != "" && code != "0")
	if !failed {
		emptyObj := false
		if env.OK == nil && code == "" {
			var obj map[string]json.RawMessage
			emptyObj = json.Unmarshal(trimmed, &obj) == nil && len(obj) == 0
		}
		if !env.DryRun && ((env.OK != nil && *env.OK) || code == "0" || emptyObj) {
			return nil
		}
		return ErrDeleteOutcomeUnknown
	}
	alreadyGone, cerr := classifyDeleteFailure(cli.Captured(trimmed, res.Stderr()))
	if alreadyGone {
		return nil
	}
	if cerr != nil {
		if signedOut(cerr) {
			r.InvalidateAuth()
		}
		return cerr
	}
	return ErrDeleteOutcomeUnknown
}

func (r *Runner) rawSearch(ctx context.Context, args []string) (json.RawMessage, error) {
	out, err := r.Execute(ctx, args, cli.OutputJSON)
	if err != nil {
		return nil, err
	}
	data, err := cli.UnwrapData(out)
	if err != nil {
		return nil, cliError(KindOther, errors.New("invalid search JSON"))
	}
	return data, nil
}

// Message lookup and recall have independent outcome rules for failed calls.
func (r *Runner) runCommand(ctx context.Context, args []string, identity string) (cli.Result, error) {
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return cli.Result{}, err
	}
	return r.Invoke(ctx, profile, args, cli.OutputJSON, identity, nil)
}

func parseConfigInfo(raw []byte) ConfigInfo {
	appID, brand := cli.ParseConfigInfo(raw)
	return ConfigInfo{AppID: appID, Brand: brand}
}

func parseLoginInfo(line string) (LoginInfo, bool) {
	u, code, ok := cli.ParseLoginInfo(line)
	if !ok {
		return LoginInfo{}, false
	}
	return LoginInfo{URL: u, UserCode: code}, true
}

// shellQuote quotes s safely across POSIX shells (sh/bash/zsh), fish, and csh/tcsh.
func shellQuote(s string) string { return cli.ShellQuote(s) }

func classifyDeleteFailure(result commandResult) (alreadyGone bool, err error) {
	class, kind, scopes, detail := cli.ClassifyDeleteFailure(result)
	switch class {
	case cli.DeleteAlreadyGone:
		return true, nil
	case cli.DeleteNotRecallable:
		return false, ErrDeleteNotRecallable
	case cli.DeleteRefused:
		return false, fmt.Errorf("%w: %s", ErrDeleteRefused, detail)
	case cli.DeleteCLIError:
		switch ErrorKind(kind.String()) {
		case KindBotNotInChat:
			return false, &Error{Kind: KindBotNotInChat}
		case KindRateLimited:
			return false, &Error{Kind: KindRateLimited}
		case KindExpired:
			return false, cliError(KindExpired, nil)
		case KindNotLoggedIn:
			return false, cliError(KindNotLoggedIn, nil)
		case KindMissingPermission:
			return false, &Error{Kind: KindMissingPermission, MissingScopes: scopes}
		}
	}
	return false, ErrDeleteOutcomeUnknown
}

func classifyMessageLookupFailure(result commandResult) (notFound bool, err error) {
	notFound, missingScope, kind, scopes := cli.ClassifyMessageLookupFailure(result)
	if notFound {
		return true, nil
	}
	if missingScope {
		e := cliError(KindMissingPermission, ErrMessageReadScopeMissing)
		e.MissingScopes = scopes
		return false, e
	}
	switch ErrorKind(kind.String()) {
	case KindBotNotInChat:
		return false, &Error{Kind: KindBotNotInChat}
	case KindRateLimited:
		return false, &Error{Kind: KindRateLimited}
	case KindExpired:
		return false, cliError(KindExpired, nil)
	case KindNotLoggedIn:
		return false, cliError(KindNotLoggedIn, nil)
	case KindMissingPermission:
		return false, &Error{Kind: KindMissingPermission}
	default:
		return false, cliError(KindOther, errors.New("message query failed"))
	}
}
