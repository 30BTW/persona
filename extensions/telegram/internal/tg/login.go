package telegram

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/telegram/internal/connector"
)

var errLoginSuperseded = errors.New("登录状态已变更，请重新开始")

// Sign-in steps (connector.Login): the API credentials, the phone number, the code, the 2FA password.
const (
	stepCredentials = "credentials"
	stepPhone       = "phone"
	stepCode        = "code"
	stepPassword    = "password"
)

const credentialsHint = "去 my.telegram.org，用你的 Telegram 账号登录，进 API development tools 建一个应用，把 api_id 和 api_hash 填到这里。" +
	"它们和登录后的会话一起加密存在 hub 上，退出登录时一起删掉。"

func credentialsPrompt(problem string) connector.Prompt {
	return connector.Prompt{Step: stepCredentials, Hint: credentialsHint, Error: problem, Fields: []connector.Field{
		{Name: "api_id", Label: "api_id", Placeholder: "1234567"},
		{Name: "api_hash", Label: "api_hash", Secret: true, Placeholder: "32 位字母和数字"},
	}}
}

func phonePrompt(problem string) connector.Prompt {
	return connector.Prompt{Step: stepPhone, Error: problem, Hint: "带国家区号，比如 +86 开头。",
		Fields: []connector.Field{{Name: "phone", Label: "手机号", Placeholder: "+1 555 0100"}}}
}

func codePrompt(via, problem string) connector.Prompt {
	return connector.Prompt{Step: stepCode, Hint: via, Error: problem,
		Fields: []connector.Field{{Name: "code", Label: "验证码", Placeholder: "12345"}}}
}

func passwordPrompt(hint, problem string) connector.Prompt {
	h := "这个账号开了两步验证，填它的密码。"
	if hint != "" {
		h += "密码提示：" + hint
	}
	return connector.Prompt{Step: stepPassword, Hint: h, Error: problem,
		Fields: []connector.Field{{Name: "password", Label: "两步验证密码", Secret: true}}}
}

var apiHashForm = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// connectWait is how long a step waits for the client to connect with new credentials.
var connectWait = 30 * time.Second

// LoginStep goes one step of the sign-in. A mistake the user can fix (a wrong code) asks the same step again with a
// reason; an error is for what should not happen.
func (c *Conn) LoginStep(ctx context.Context, step string, v map[string]string) (connector.Prompt, error) {
	if err := ctx.Err(); err != nil {
		return connector.Prompt{}, err
	}
	st, err := c.load(ctx)
	if err != nil {
		return connector.Prompt{}, err
	}
	switch step {
	case "":
		if !st.hasCredentials() {
			return credentialsPrompt(""), nil
		}
		if s := c.Status(ctx); s.State == connector.StateOK || s.State == connector.StateRateLimited { // signed in, waiting
			return connector.Prompt{Done: true, Account: s.Account}, nil
		}
		return phonePrompt(""), nil
	case stepCredentials:
		return c.stepCredentials(ctx, v)
	case stepPhone, stepCode, stepPassword:
	default:
		return connector.Prompt{}, fmt.Errorf("unknown login step %q", step)
	}
	if !st.hasCredentials() {
		return credentialsPrompt(""), nil
	}
	cl, gen, hasCreds := c.waitClient(ctx)
	if !hasCreds {
		return credentialsPrompt(""), nil
	}
	if cl == nil {
		if err := ctx.Err(); err != nil {
			return connector.Prompt{}, err
		}
		return phonePrompt("连不上 Telegram，稍后再试（" + c.Status(ctx).Error + "）"), nil
	}
	switch step {
	case stepPhone:
		phone := strings.TrimSpace(v["phone"])
		if phone == "" {
			return phonePrompt("填上手机号"), nil
		}
		hash, via, err := cl.SendCode(ctx, phone)
		if err != nil {
			if ctx.Err() != nil {
				return connector.Prompt{}, ctx.Err()
			}
			if why, ok := userError(err); ok {
				return phonePrompt(why), nil
			}
			return connector.Prompt{}, scrubbed(err)
		}
		c.mu.Lock()
		if c.gen != gen || c.cl != cl || !c.st.hasCredentials() {
			c.mu.Unlock()
			return connector.Prompt{}, errLoginSuperseded
		}
		c.pending.phone, c.pending.hash, c.pending.gen = phone, hash, gen
		c.mu.Unlock()
		return codePrompt(via, ""), nil
	case stepCode:
		c.mu.Lock()
		var phone, hash string
		if c.gen == gen && c.pending.gen == gen {
			phone, hash = c.pending.phone, c.pending.hash
		}
		c.mu.Unlock()
		if hash == "" {
			return phonePrompt("先填手机号收验证码"), nil
		}
		me, err := cl.SignIn(ctx, phone, strings.TrimSpace(v["code"]), hash)
		switch {
		case err == errPasswordNeeded:
			if !c.isCurrent(cl, gen) {
				return connector.Prompt{}, errLoginSuperseded
			}
			hint, _ := cl.PasswordHint(ctx)
			return passwordPrompt(hint, ""), nil
		case isError(err, "PHONE_CODE_EXPIRED"):
			c.mu.Lock()
			if c.gen == gen && c.pending.gen == gen {
				c.pending.phone, c.pending.hash, c.pending.gen = "", "", 0
			}
			c.mu.Unlock()
			return phonePrompt("验证码过期了，重新收一个"), nil
		case err != nil:
			if ctx.Err() != nil {
				return connector.Prompt{}, ctx.Err()
			}
			if why, ok := userError(err); ok {
				return codePrompt("", why), nil
			}
			return connector.Prompt{}, scrubbed(err)
		}
		return c.signedIn(ctx, cl, gen, me)
	case stepPassword:
		me, err := cl.Password(ctx, v["password"])
		if err != nil {
			if ctx.Err() != nil {
				return connector.Prompt{}, ctx.Err()
			}
			if why, ok := userError(err); ok {
				hint, _ := cl.PasswordHint(ctx)
				return passwordPrompt(hint, why), nil
			}
			return connector.Prompt{}, scrubbed(err)
		}
		return c.signedIn(ctx, cl, gen, me)
	}
	return connector.Prompt{}, fmt.Errorf("unknown login step %q", step)
}

func (c *Conn) isCurrent(cl client, gen uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen == gen && c.cl == cl && c.st.hasCredentials()
}

// stepCredentials checks the API credentials against Telegram and keeps them; the client connects with them.
func (c *Conn) stepCredentials(ctx context.Context, v map[string]string) (connector.Prompt, error) {
	if err := ctx.Err(); err != nil {
		return connector.Prompt{}, err
	}
	id, err := strconv.Atoi(strings.TrimSpace(v["api_id"]))
	hash := strings.TrimSpace(v["api_hash"])
	if err != nil || id <= 0 || !apiHashForm.MatchString(hash) {
		return credentialsPrompt("api_id 是一串数字，api_hash 是 32 位字母和数字，照 my.telegram.org 上的填"), nil
	}
	cctx, cancel := context.WithTimeout(ctx, connectWait)
	defer cancel()
	probe, err := c.dial(cctx, creds{id, hash}, &memSession{}, c.gate, func() {}) // the same gate: the same account's machine
	if err == nil {
		err = probe.Check(cctx)
	}
	cancel() // the probe's connection ends here
	if err != nil {
		if ctx.Err() != nil {
			return connector.Prompt{}, ctx.Err()
		}
		if isError(err, "API_ID_INVALID", "API_ID_PUBLISHED_FLOOD") {
			return credentialsPrompt("Telegram 不认这个 api_id / api_hash"), nil
		}
		if why, ok := userError(err); ok { // a flood wait
			return credentialsPrompt(why), nil
		}
		return credentialsPrompt("连不上 Telegram，稍后再试（" + explain(err) + "）"), nil
	}

	next := stored{APIID: id, APIHash: hash}
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	if err := c.persist(ctx, next); err != nil {
		return connector.Prompt{}, err
	}

	c.mu.Lock()
	c.gen++
	stop := c.stop
	c.cl, c.stop = nil, nil
	c.st, c.loaded = next, true
	c.pending.phone, c.pending.hash, c.pending.gen = "", "", 0
	c.lastSync = time.Time{} // a sign-in from the start, as after signing out
	c.status = connector.Status{State: connector.StateNotSignedIn, Via: next.via(), Error: "还没登录 Telegram"}
	c.clearBoxLocked()
	c.broadcastStateLocked()
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.kick()
	return phonePrompt(""), nil
}

// waitClient waits for Run to connect (the credentials just changed), or gives nil.
func (c *Conn) waitClient(ctx context.Context) (client, uint64, bool) {
	timer := time.NewTimer(connectWait)
	defer timer.Stop()
	for {
		c.mu.Lock()
		cl, gen, hasCreds := c.cl, c.gen, c.st.hasCredentials()
		if cl != nil || !hasCreds {
			c.mu.Unlock()
			return cl, gen, hasCreds
		}
		if ctx.Err() != nil {
			c.mu.Unlock()
			return nil, 0, true
		}
		if c.stateCh == nil {
			c.stateCh = make(chan struct{})
		}
		ch := c.stateCh
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, 0, true
		case <-timer.C:
			return nil, 0, true
		case <-ch:
		}
	}
}

func (c *Conn) signedIn(ctx context.Context, cl client, gen uint64, me string) (connector.Prompt, error) {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()

	c.mu.Lock()
	if c.gen != gen || c.cl != cl || !c.st.hasCredentials() {
		c.mu.Unlock()
		return connector.Prompt{}, errLoginSuperseded
	}
	next := c.st
	next.Account = me
	via := c.st.via()
	c.mu.Unlock()

	_ = c.persist(ctx, next)

	c.mu.Lock()
	if c.gen != gen || c.cl != cl || !c.st.hasCredentials() {
		c.mu.Unlock()
		return connector.Prompt{}, errLoginSuperseded
	}
	c.pending.phone, c.pending.hash, c.pending.gen = "", "", 0
	c.st.Account = me
	c.status = connector.Status{State: connector.StateOK, Account: me, Via: via}
	c.mu.Unlock()
	c.updated() // the inbox and the archive start now
	return connector.Prompt{Done: true, Account: me}, nil
}

// Logout ends the session at Telegram and forgets the credentials and the session.
func (c *Conn) Logout(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := c.load(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	cl, gen := c.cl, c.gen
	c.mu.Unlock()
	if cl != nil {
		// Only a session Telegram says is not signed in is forgotten without auth.logOut: when it could not be asked
		// (a flood wait, the network), the session is kept for another try, as it is still signed in there.
		_, ok, err := cl.Me(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return c.writeError(err)
		}
		if ok {
			if err := cl.LogOut(ctx); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return scrubbed(err)
			}
		}
	}
	c.saveMu.Lock()
	defer c.saveMu.Unlock()

	c.mu.Lock()
	if c.gen != gen {
		c.mu.Unlock()
		return nil
	}
	c.gen++
	stop := c.stop
	c.cl, c.stop = nil, nil
	c.st = stored{}
	c.pending.phone, c.pending.hash, c.pending.gen = "", "", 0
	c.lastSync = time.Time{} // the account's archive: the next one starts with none
	c.status = connector.Status{State: connector.StateNotSignedIn, Error: "还没填 Telegram 的 API 凭据"}
	c.clearBoxLocked()
	c.broadcastStateLocked()
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.kick()
	return c.persist(ctx, stored{})
}

// memSession keeps a session in memory: the credentials' probe connection.
type memSession struct {
	mu   sync.Mutex
	data []byte
}

func (m *memSession) LoadSession(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		return nil, errNoSession
	}
	return append([]byte(nil), m.data...), nil
}

func (m *memSession) StoreSession(_ context.Context, d []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = append([]byte(nil), d...)
	return nil
}
