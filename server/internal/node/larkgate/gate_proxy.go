package larkgate

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/actionbatchgate"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The command gates' credentials stay in the node (#1317). An assistant process gets, for a gate with Auth, its
// BaseEnv pointing at this proxy (http://127.0.0.1:<port>/<key>, a key of its own that goes when the process ends)
// and none of the credentials. The proxy adds them and holds every request to the gate's rules, however it was sent
// (the gated command, curl, a script): allow goes, deny is refused, and a call to confirm goes only once, after
// larkCheck let that very call through (the phone confirmed it, or "Always allow in this session" covers it). Printing the
// environment so yields an address that works on this machine only and skips nothing.
//
// In a conversation in a space (docs/assistant/health.md "Outbound") every write goes that way, whatever the rules say: the address of
// a process started in a space is marked so when it is opened, and a write there goes only with the grant larkCheck
// gave it after the phone confirmed, as larkCheck itself holds it. Reads go as everywhere.
//
// The proxy also sees what the API answered. A write it forwarded that came back 2xx is told to the manager
// (proto.MethodLarkSent), which keeps it in the sent-as-user ledger with how the gate let it through (docs/extensions/connectors.md
// "Sent as the user", #5278): the gate decides before the command runs and cannot know whether it sent. What does not
// pass here is not in the ledger: lark-cli carries its own credentials, and a gate without Auth puts them in the
// command's environment.
//
// The report also carries the id the API's answer gave for the message the write made (LarkSent.MessageRef), so that a
// row can name it (docs/extensions/connectors.md "Sent as the user"). The proxy only watches the answer on its way to the
// command: it keeps a copy of its first gateReplyMax bytes and reads the id from the copy once the answer has been
// passed on. What the command gets is what the API sent, as it came and when it came.

const (
	// gateTextMost: the most of a write's words (characters) told to the manager for the ledger.
	gateTextMost = 4000
	// gateReplyMax: the most of an answer's body copied to read the message id from; an answer longer than that (or,
	// compressed, longer once read) is not read and the write is told with no id.
	gateReplyMax = 256 << 10
	// gateReportsMax: reports to the manager in flight at once. A flood of allowed writes does not pile up goroutines
	// behind a slow manager: one over the limit waits up to gateReportWait for a place, then is logged and not told.
	gateReportsMax = 32
	gateReportWait = time.Second
	// gateReportFor: how long a report may take.
	gateReportFor = 15 * time.Second
)

// Endpoint is the connection serving the hub now, as the proxy asks it: what the rules are, what it knows of a
// conversation, and where to tell of what went out. Every answer is the connection's own result; what an address stands
// for and what was let through stay in the proxy.
type Endpoint interface {
	// GatePolicy is the execution policy for a request at command's address, asked of the hub again when it lacks it.
	GatePolicy(ctx context.Context, command string) execpolicy.Snapshot
	// Policy is where that policy is published: a grant is used only under the generation it was given in.
	Policy() *execpolicy.PolicyStore
	// ObserveTransport drops the policy when the hub's transport was lost or replaced since it was last looked at.
	ObserveTransport()
	// RemoteSession says whether session confirms its writes because it runs, or ran, on a remote runtime.
	RemoteSession(session string) bool
	// TaintConfirms says whether session confirms its writes because external content reached it.
	TaintConfirms(session string) bool
	// SpendBatch uses up the one item of an approved batch that is exactly this call.
	SpendBatch(ctx context.Context, generation uint64, session string, g proto.CommandGate, c LarkCall) (proto.LarkLetThrough, bool)
	// ApproveLarkCLI answers lark-cli's shim, which asks before it runs. space and remote are the address's.
	ApproveLarkCLI(w http.ResponseWriter, r *http.Request, session string, space, remote bool)
	// Peer is the hub (nil without one).
	Peer() *rpc.Peer
	Logf(format string, args ...any)
}

// Proxy adds the gates' credentials to the requests of the addresses it gave out and holds each to the gate's rules
// (above). Only it writes which conversation an address stands for, which conversations confirm every write, and what
// was let through once.
type Proxy struct {
	// cur is the connection whose config (credentials, rules) requests go by: the one serving the hub now.
	cur sessionexec.ConnectionRef[Endpoint]

	mu            sync.Mutex
	ln            net.Listener
	keys          map[string]gateKey        // key → the gate's command and the conversation its process was started for
	sessionLeases map[gateSessionKey]string // (session, command) → active key in keys for runtime assistant sessions
	grants        execpolicy.GrantStore
	// spaces: the conversations known to be in a space (MarkSpace). A conversation does not change space, so one
	// stays in it, and only the ones in a space are kept.
	spaces map[string]struct{}
	// remotes latches conversations known to carry remote-runtime confirm-writes posture (MarkRemote).
	remotes map[string]struct{}

	// reporting holds a slot for each report to the manager in flight (gateReportsMax).
	reporting chan struct{}

	// sp is the lazy loopback attribution proxy sharing this Proxy's owner lifecycle.
	sp sourceproxy.Lazy
}

// gateSessionKey identifies one idempotent session-scoped proxy lease.
type gateSessionKey struct {
	session string
	command string
}

// gateKey is what an address at the proxy stands for.
type gateKey struct {
	command string
	// session is the conversation the process was started for ("" when none is known). The assistant's process serves
	// one, so a write a rule allowed belongs to it.
	session string
	// space: the process was started in a space. Decided once, from the directory the node started it in,
	// when its address is opened: the address stays with that one process, so it never serves another space.
	space bool
	// remote: the conversation carries the remote-runtime confirm-writes posture.
	remote bool
}

func newProxy() *Proxy {
	return &Proxy{
		keys:          map[string]gateKey{},
		sessionLeases: map[gateSessionKey]string{},
		reporting:     make(chan struct{}, gateReportsMax),
	}
}

// Gates is where a process has its one gate proxy, or a connection with no process-long owner has its own. The zero
// Gates has none yet.
type Gates struct {
	mu sync.Mutex
	p  *Proxy
}

// Use is the proxy, made at its first use (it listens once a process needs an address).
func (g *Gates) Use() *Proxy {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.p == nil {
		g.p = newProxy()
	}
	return g.p
}

// Existing is the proxy if it was made already, nil otherwise: a question never makes one. A nil Proxy knows no
// conversation and has nothing to release.
func (g *Gates) Existing() *Proxy {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.p
}

// Serve makes e the connection requests go by from now on. release ends that and says whether it did: a connection
// already replaced takes nothing from the one after it.
func (p *Proxy) Serve(e Endpoint) (release func() bool) { return p.cur.Bind(e).Release }

// Serving is the connection requests go by now, nil when none serves.
func (p *Proxy) Serving() Endpoint { return p.cur.Load() }

func (p *Proxy) ensureListenerLocked() error {
	if p.ln != nil {
		return nil
	}
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if ln, err = osproc.Listen("tcp", "[::1]:0"); err != nil {
			return err
		}
	}
	p.ln = ln
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = srv.Serve(ln) }()
	return nil
}

func (p *Proxy) allocKeyLocked(gk gateKey) (key, base string, err error) {
	if err := p.ensureListenerLocked(); err != nil {
		return "", "", err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	key = hex.EncodeToString(b)
	p.keys[key] = gk
	return key, "http://" + p.ln.Addr().String() + "/" + key, nil
}

// OpenIn gives one process of the assistant, the one started for session ("" when that is not known yet: NameAddr gives
// it later), its own address for command's gate: the base to put in its BaseEnv, and release, which takes the address
// back when the process ends. space says whether the process is in a space; remote says whether the session has
// remote-runtime confirm-writes posture.
func (p *Proxy) OpenIn(command, session string, space, remote bool) (base string, release func(), err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key, base, err := p.allocKeyLocked(gateKey{command: command, session: session, space: space, remote: remote})
	if err != nil {
		return "", nil, err
	}
	return base, func() {
		p.mu.Lock()
		if gk, ok := p.keys[key]; ok {
			delete(p.keys, key)
			if gk.session != "" {
				lk := gateSessionKey{session: gk.session, command: gk.command}
				if p.sessionLeases[lk] == key {
					delete(p.sessionLeases, lk)
				}
			}
		}
		p.mu.Unlock()
	}, nil
}

// OpenSession returns an idempotent session-scoped proxy address for (session, command), creating one on first use
// and reusing it across subsequent runtime RPCs until ReleaseSession/ReleaseSessions revokes it. space and remote
// latch monotonically (never downgraded).
func (p *Proxy) OpenSession(command, session string, space, remote bool) (base string, err error) {
	if session == "" {
		return "", errors.New("gate proxy session lease requires a session id")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureListenerLocked(); err != nil {
		return "", err
	}
	if _, ok := p.spaces[session]; ok {
		space = true
	}
	if _, ok := p.remotes[session]; ok {
		remote = true
	}
	lk := gateSessionKey{session: session, command: command}
	if key, ok := p.sessionLeases[lk]; ok {
		if gk, live := p.keys[key]; live {
			if space {
				gk.space = true
			}
			if remote {
				gk.remote = true
			}
			p.keys[key] = gk
			return "http://" + p.ln.Addr().String() + "/" + key, nil
		}
		delete(p.sessionLeases, lk)
	}
	key, base, err := p.allocKeyLocked(gateKey{command: command, session: session, space: space, remote: remote})
	if err != nil {
		return "", err
	}
	if p.sessionLeases == nil {
		p.sessionLeases = map[gateSessionKey]string{}
	}
	p.sessionLeases[lk] = key
	return base, nil
}

// BindSessionAddr promotes an unnamed address opened before session.start returned its session id into the
// session-scoped lease for (session, command). space and remote latch monotonically.
func (p *Proxy) BindSessionAddr(base, session string, space, remote bool) {
	if base == "" || session == "" {
		return
	}
	key := base[strings.LastIndex(base, "/")+1:]
	p.mu.Lock()
	defer p.mu.Unlock()
	gk, ok := p.keys[key]
	if !ok {
		return
	}
	if gk.session == "" {
		gk.session = session
	}
	if _, ok := p.spaces[gk.session]; ok {
		space = true
	}
	if _, ok := p.remotes[gk.session]; ok {
		remote = true
	}
	if space {
		gk.space = true
	}
	if remote {
		gk.remote = true
	}
	p.keys[key] = gk
	if p.sessionLeases == nil {
		p.sessionLeases = map[gateSessionKey]string{}
	}
	lk := gateSessionKey{session: gk.session, command: gk.command}
	if prev, exists := p.sessionLeases[lk]; exists && prev != key {
		delete(p.keys, prev)
	}
	p.sessionLeases[lk] = key
}

// ReleaseSession revokes all session-scoped proxy addresses leased to session.
func (p *Proxy) ReleaseSession(session string) {
	if session != "" {
		p.ReleaseSessions([]string{session})
	}
}

// ReleaseSessions revokes all session-scoped proxy addresses leased to any id in sessions.
// Space and remote latches are kept so confirm-writes boundaries cannot be downgraded.
func (p *Proxy) ReleaseSessions(sessions []string) {
	if p == nil || len(sessions) == 0 {
		return
	}
	p.sp.ReleaseSessions(sessions)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sessionLeases) == 0 {
		return
	}
	var drop map[string]struct{}
	if len(sessions) > 1 {
		drop = make(map[string]struct{}, len(sessions))
		for _, s := range sessions {
			if s != "" {
				drop[s] = struct{}{}
			}
		}
	}
	for lk, key := range p.sessionLeases {
		match := false
		if drop != nil {
			_, match = drop[lk.session]
		} else {
			match = sessions[0] != "" && lk.session == sessions[0]
		}
		if match {
			delete(p.keys, key)
			delete(p.sessionLeases, lk)
		}
	}
}

// NameAddr says which conversation the address base stands for, when it was opened for a process that did not know its
// conversation yet (a new Codex conversation has an id only once its thread starts). An address that has one keeps it;
// remote only latches true.
func (p *Proxy) NameAddr(base, session string, remote bool) {
	if session == "" && !remote {
		return
	}
	key := base[strings.LastIndex(base, "/")+1:]
	p.mu.Lock()
	defer p.mu.Unlock()
	if gk, ok := p.keys[key]; ok {
		if gk.session == "" && session != "" {
			gk.session = session
		}
		if remote {
			gk.remote = true
		}
		p.keys[key] = gk
	}
}

// MarkSpace notes that session is a conversation in a space (larkCheck asks SpaceSession).
func (p *Proxy) MarkSpace(session string) {
	if session == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.spaces == nil {
		p.spaces = map[string]struct{}{}
	}
	p.spaces[session] = struct{}{}
}

// SpaceSession says whether session was noted as a conversation in a space: the space its process was started in.
func (p *Proxy) SpaceSession(session string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.spaces[session]
	return ok && session != ""
}

// MarkRemote latches that session carries remote-runtime confirm-writes posture.
func (p *Proxy) MarkRemote(session string) {
	if session == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.remotes == nil {
		p.remotes = map[string]struct{}{}
	}
	p.remotes[session] = struct{}{}
}

// RemoteSession reports whether session was latched with remote-runtime confirm-writes posture.
func (p *Proxy) RemoteSession(session string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.remotes[session]
	return ok && session != ""
}

// Close stops listening and forgets every address and grant (tests; the node's proxy lives as long as the node).
func (p *Proxy) Close() {
	defer p.sp.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
	clear(p.keys)
	clear(p.sessionLeases)
	p.grants.Clear()
}

// Issue lets the calls larkCheck let through for session go once each: those of gates with Auth (lark-cli and the
// others carry their own credentials). through is how they were let through, which the proxy tells the manager once the
// API has taken one (the sent-as-user ledger).
func (p *Proxy) Issue(snapshot execpolicy.Snapshot, session string, calls []LarkCall, through proto.LarkLetThrough, now time.Time) {
	gates := snapshot.Config().Gates
	for _, c := range calls {
		if c.QueryUnknown {
			continue // rule-allowed calls need no grant; larkCheck refused every confirmation-required unknown query
		}
		if !c.CLI && c.Gate >= 0 && c.Gate < len(gates) && gates[c.Gate].Auth != nil {
			p.issue(snapshot, gates[c.Gate], session, c, through, now)
		}
	}
}

// issue lets c go once. The parse of the command knows which shell bodies are literal. Pin every inspectable JSON
// value and never downgrade ambiguous JSON to a wildcard.
func (p *Proxy) issue(snapshot execpolicy.Snapshot, gate proto.CommandGate, session string, c LarkCall, through proto.LarkLetThrough, now time.Time) {
	var match func([]byte) bool
	if c.BodyLiteral || !strings.Contains(c.Body, "$") {
		if c.FileBodyAmbiguous {
			return
		}
		if v, ok := DecodeGateJSON([]byte(c.Body)); ok {
			match = matchGateBody(v)
		} else if !c.FileBodyTruncated && IsAmbiguousJSONPayload([]byte(c.Body)) {
			return
		}
	}
	p.grants.Issue(snapshot, approvedTarget(gate, session, c), match, nil, through, now)
}

// IssueEdited lets c go once with exactly its JSON body, which goes out as rewrite when that is not nil. It pins the
// body also when the edited text contains '$': the dynamic-body wildcard of Issue is deliberately not used here.
func (p *Proxy) IssueEdited(snapshot execpolicy.Snapshot, session string, c LarkCall, rewrite []byte, through proto.LarkLetThrough, now time.Time) error {
	gates := snapshot.Config().Gates
	if c.Gate < 0 || c.Gate >= len(gates) || gates[c.Gate].Auth == nil {
		return errors.New("the edited command has no authenticated gate")
	}
	body, ok := DecodeGateJSON([]byte(c.Body))
	if !ok {
		return errors.New("edited body is not unambiguous JSON")
	}
	if !p.grants.Issue(snapshot, approvedTarget(gates[c.Gate], session, c), matchGateBody(body), rewrite, through, now) {
		return errors.New("unverified policy for edited command")
	}
	return nil
}

// Pending is how each call let through and not sent yet was let through, oldest first.
func (p *Proxy) Pending() []proto.LarkLetThrough { return p.grants.Pending() }

// Rules use the path relative to a gate. The one-use grant covers the
// complete route that the script is expected to send to the proxy.
func approvedTarget(gate proto.CommandGate, session string, c LarkCall) execpolicy.Target {
	path := execpolicy.GatePathPrefix(gate.PathPrefix) + c.Path
	return execpolicy.NewTarget(gate.Command, session, c.Method, path, c.Query, c.Account)
}

func matchGateBody(confirmed any) func([]byte) bool {
	return func(body []byte) bool {
		sent, ok := DecodeGateJSON(body)
		return ok && GateJSONEqual(confirmed, sent)
	}
}

func (p *Proxy) take(store *execpolicy.PolicyStore, snapshot execpolicy.Snapshot, k gateKey, c LarkCall, body []byte, isJSON, requireSession bool) (string, proto.LarkLetThrough, []byte, bool) {
	if !isJSON {
		body = nil
	}
	bound := k.space || k.remote || requireSession
	return p.grants.Consume(store, snapshot, execpolicy.NewTarget(k.command, k.session, c.Method, c.Path, c.Query, c.Account), bound, body, time.Now())
}

// ServeHTTP is a request of a gated command's (or anything else the assistant runs) to its API.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	p.mu.Lock()
	gk, ok := p.keys[key]
	p.mu.Unlock()
	command := gk.command
	binding := p.cur.Snapshot()
	n := binding.Value()
	if !ok || n == nil {
		http.NotFound(w, r)
		return
	}
	if command == "lark-cli" {
		if r.Method != http.MethodPost || rest != "" || gk.session == "" {
			http.Error(w, "invalid CLI approval request", http.StatusBadRequest)
			return
		}
		n.ApproveLarkCLI(w, r, gk.session, gk.space, gk.remote)
		return
	}
	snapshot := n.GatePolicy(r.Context(), command)
	cfg := snapshot.Config()
	if !snapshot.Verified() {
		gateRefuse(w, http.StatusServiceUnavailable, i18n.T(i18n.From(r.Context()), "node-larkgate.refresh_unavailable"))
		return
	}
	gi := slices.IndexFunc(cfg.Gates, func(g proto.CommandGate) bool { return g.Command == command && g.Auth != nil })
	if gi < 0 {
		gateRefuse(w, http.StatusServiceUnavailable, command+" 现在用不了：提供它的扩展停用了，或者 hub 没给它凭据。")
		return
	}
	g := cfg.Gates[gi]
	var up *url.URL
	if !g.Relay { // a relayed gate's API is the extension's socket at the manager (gate.relay, #12904)
		var err error
		up, err = url.Parse(g.Env[g.BaseEnv])
		if err != nil || up.Host == "" || up.Scheme != "http" && up.Scheme != "https" {
			gateRefuse(w, http.StatusServiceUnavailable, command+" 没有可用的接口地址（扩展没给，或者给的不对）。")
			return
		}
		// A sandboxed extension names this machine's loopback as host.persona.internal (#13540): the node dials
		// 127.0.0.1 itself.
		if strings.EqualFold(up.Hostname(), "host.persona.internal") {
			if p := up.Port(); p != "" {
				up.Host = net.JoinHostPort("127.0.0.1", p)
			} else {
				up.Host = "127.0.0.1"
			}
		}
	}
	restPath, err := secgate.ValidateProxyPath(rest)
	if err != nil {
		gateRefuse(w, http.StatusBadRequest, "路径不对："+err.Error())
		return
	}
	// The call as larkCheck reads `<command> METHOD PATH`: the path past the base, without the gate's prefix.
	c := LarkCall{Gate: gi, Method: strings.ToUpper(r.Method), Path: execpolicy.GateRelativePath(restPath, g.PathPrefix), Query: r.URL.RawQuery,
		Account: gateAgentRequestAccount(g, r)}
	var body []byte
	isJSON := false
	if inspectableJSONContentType(r.Header.Values("Content-Encoding"), r.Header.Values("Content-Type")) {
		if body, err = io.ReadAll(io.LimitReader(r.Body, gateBodyMax+1)); err != nil {
			gateRefuse(w, http.StatusBadRequest, "读不完请求："+err.Error())
			return
		}
		isJSON = len(body) <= gateBodyMax // longer: no rule's body matches it, nor does a body confirmed
		if isJSON {
			if len(bytes.TrimSpace(body)) == 0 {
				c.Body = ""
			} else if InspectableJSONObject(body) {
				c.Body = string(body)
			} else {
				c.OpaqueBody = true
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		} else {
			c.OpaqueBody = true
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), gateRest(r, len(body))))
		}
	} else {
		if r.ContentLength > 0 {
			c.OpaqueBody = true
		} else if r.Body != nil && r.Body != http.NoBody {
			var peek [1]byte
			n, perr := io.ReadFull(r.Body, peek[:])
			if n > 0 {
				c.OpaqueBody = true
				r.Body = newGateBody(io.MultiReader(bytes.NewReader(peek[:n]), r.Body), r.Body)
			} else if perr != nil && perr != io.EOF {
				gateRefuse(w, http.StatusBadRequest, "读不完请求："+perr.Error())
				return
			} else {
				r.Body = http.NoBody
				r.ContentLength = 0
				r.TransferEncoding = nil
			}
		}
		if r.ContentLength > 0 {
			r.Body = newGateBody(gateRest(r, 0), r.Body)
		}
	}
	// Reading a request body can outlive a lease, transport or policy.
	n.ObserveTransport()
	p.mu.Lock()
	live, leased := p.keys[key]
	p.mu.Unlock()
	if !leased || live != gk || !binding.Current() || n.Policy().Snapshot().Generation() != snapshot.Generation() {
		gateRefuse(w, http.StatusServiceUnavailable, i18n.T(i18n.From(r.Context()), "node-larkgate.refresh_unavailable"))
		return
	}
	// How the call was let through, for the ledger once the API has taken it.
	actual := c
	actual.Path = restPath
	session, through := gk.session, proto.LarkLetThrough{}
	taintEnf := n.TaintConfirms(session)
	var rewriteBody []byte
	switch LarkDecision(cfg, c) {
	case "allow":
		// A call larkCheck confirmed and a rule allows too (a space, remote runtime, or tainted enforcing conversation confirms what a rule allows)
		// was let through by the card: it uses up its grant, as a confirmed call does. In those conversations
		// a write goes only so: a rule's allow is not the phone's yes.
		if owner, proof, rewrite, ok := p.take(n.Policy(), snapshot, gk, actual, body, isJSON, taintEnf); ok {
			session, through, rewriteBody = cmp.Or(owner, session), proof, rewrite
		} else if (gk.space || gk.remote || taintEnf || n.RemoteSession(session)) && !LarkGateRead(g, c) {
			gateNeedsPhone(w, command, c)
			return
		} else if rule, ok := FirstLarkForGate(g, c); ok {
			through = proto.LarkLetThrough{Kind: proto.LarkThroughRule, Rule: &rule}
		}
	case "deny":
		gateRefuse(w, http.StatusForbidden, "这个操作按配置不允许（"+c.Method+" "+c.Path+"）。")
		return
	default:
		if isJSON && !c.OpaqueBody && !gk.space && !gk.remote && !taintEnf && actionbatchgate.ExactHTTP(r, g, rest, c.Path, GateAgentAccountHeader(g)) {
			if proof, ok := n.SpendBatch(r.Context(), snapshot.Generation(), session, g, c); ok {
				through = proof
				break
			}
		}
		owner, proof, rewrite, ok := p.take(n.Policy(), snapshot, gk, actual, body, isJSON, taintEnf)
		if !ok {
			gateNeedsPhone(w, command, c)
			return
		}
		session, through, rewriteBody = cmp.Or(owner, session), proof, rewrite
	}
	if len(rewriteBody) > 0 {
		body = rewriteBody
		isJSON = true
		c.Body = ""
		c.OpaqueBody = false
		if len(bytes.TrimSpace(body)) > 0 {
			if InspectableJSONObject(body) {
				c.Body = string(body)
			} else {
				c.OpaqueBody = true
			}
		}
		if LarkDecision(cfg, c) == "deny" {
			gateRefuse(w, http.StatusForbidden, "这个操作按配置不允许（"+c.Method+" "+c.Path+"）。")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Content-Length")
		r.Header.Del("Content-Encoding")
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		r.TransferEncoding = nil
	}
	var replyBuf *gateReplyCopy
	if !LarkGateRead(g, c) {
		replyBuf = &gateReplyCopy{limit: gateReplyMax}
	}
	sw := &gateStatusWriter{w: w, reply: replyBuf}
	// Told once the answer has been passed on, also when ReverseProxy gives up on its body halfway (it panics with
	// http.ErrAbortHandler then): the API had taken the write by the time it answered 2xx. A client that went away
	// before the API answered leaves no 2xx, and whether the API executed the call is not known: nothing is told.
	defer func() {
		if sw.status/100 == 2 && !LarkGateRead(g, c) {
			p.reportSent(n, proto.LarkSent{Command: command, Method: c.Method, Path: c.Path, SessionID: session, Account: c.Account, LetThrough: through}, body, isJSON && !c.OpaqueBody, sw.reply)
		}
	}()
	if g.Relay {
		relay(r.Context(), n, sw, r, command, restPath, g.Headers)
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			out.URL.Scheme, out.URL.Host, out.Host = up.Scheme, up.Host, up.Host
			out.URL.Path = strings.TrimSuffix(up.Path, "/") + restPath
			out.URL.RawPath = strings.TrimSuffix(up.EscapedPath(), "/") + "/" + rest
			out.URL.RawQuery = r.URL.RawQuery
			for name := range out.Header {
				if !secgate.PassHeader(name, g.Headers) {
					out.Header.Del(name)
				}
			}
			if out.Header.Get("Origin") != "" { // the script names its base as the origin: the API knows its own
				out.Header.Set("Origin", up.Scheme+"://"+up.Host)
			}
			out.Header.Set(g.Auth.Header, GateAuthValue(g.Auth.Value, g.Env))
		},
		FlushInterval: -1, // streams (events, long polls) go as they come
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			gateRefuse(w, http.StatusBadGateway, command+" 的接口连不上："+err.Error())
		},
	}
	rp.ServeHTTP(sw, r)
}

// ReportSent tells the manager of a write that reached the API without passing the proxy (lark-cli's own), under the
// same bound on reports in flight.
func (p *Proxy) ReportSent(n Endpoint, s proto.LarkSent) { p.reportSent(n, s, nil, false, nil) }

// reportSent tells the manager of a write the API took. It runs once the API's answer has gone to the command and does
// not wait for the manager's: the words it said come from the body when it was JSON (proto.WrittenText), the id of the
// message from the copy of the answer's start (replyCopy), and a report that fails is only logged, the write is done all
// the same. At most gateReportsMax are in flight, the one over waiting up to gateReportWait for a place; a node without
// a hub has nobody to tell.
func (p *Proxy) reportSent(n Endpoint, s proto.LarkSent, body []byte, isJSON bool, reply *gateReplyCopy) {
	peer := n.Peer()
	if peer == nil {
		return
	}
	wait := time.NewTimer(gateReportWait)
	defer wait.Stop()
	select {
	case p.reporting <- struct{}{}:
	case <-wait.C:
		n.Logf("assistant: gate proxy: %s %s: too many reports in flight, not told of it", s.Method, s.Path)
		return
	}
	go func() {
		defer func() { <-p.reporting }()
		var reqJSON []byte
		if isJSON {
			reqJSON, s.Text = body, proto.WrittenText(body, gateTextMost)
		}
		respBody := reply.take()
		s.MessageRef = larkgateport.ExtractGateMessageRef(respBody)
		if s.DocRef == "" && (s.Method == http.MethodPost || s.Method == http.MethodPut || s.Method == http.MethodPatch) {
			s.DocRef = larkgateport.ExtractGateDocRef(s.Path, reqJSON, respBody)
		}
		body, reqJSON, respBody = nil, nil, nil // release request and response copies before the RPC
		ctx, cancel := context.WithTimeout(context.Background(), gateReportFor)
		defer cancel()
		if err := peer.Call(ctx, proto.MethodLarkSent, s, nil); err != nil { // never the words it said
			n.Logf("assistant: gate proxy: telling the manager of %s %s: %v", s.Method, s.Path, err)
		}
	}()
}

// gateNeedsPhone refuses a call that goes only after the user confirmed it on the phone, and says how to ask.
func gateNeedsPhone(w http.ResponseWriter, command string, c LarkCall) {
	gateRefuse(w, http.StatusForbidden, "这个操作要用户先在手机上确认（"+c.Method+" "+c.Path+"）：单独一条 `"+command+
		" METHOD PATH [BODY]` 发，不放进脚本、循环或 $(…) 里，确认卡片会发到用户手机上，确认过的才发得出去。")
}

// gateRefuse answers for the proxy, in JSON as the APIs do: the gated command prints it, so the model reads why.
func gateRefuse(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "from": "persona gate"})
}

// ListenUnix serves the proxy over the private local socket too, until the returned func. A runner retries dialing it,
// never a dispatched API call.
func (p *Proxy) ListenUnix(socket string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return nil, err
	}
	ln, err := osproc.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(socket, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	server := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = server.Serve(ln) }()
	return func() { _ = server.Close(); _ = os.Remove(socket) }, nil
}

// Addr is the local listener's address ("" when the proxy does not listen).
func (p *Proxy) Addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln == nil {
		return ""
	}
	return p.ln.Addr().String()
}

// AsksLarkCLI says whether session has a live address for lark-cli's shim, which then asks before each run.
func (p *Proxy) AsksLarkCLI(session string) bool {
	if p == nil || session == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, gk := range p.keys {
		if gk.command == "lark-cli" && gk.session == session {
			return true
		}
	}
	return false
}

// Sources is the loopback proxy that attributes model requests; it ends with this one's conversations. nil on a nil
// Proxy.
func (p *Proxy) Sources() *sourceproxy.Lazy {
	if p == nil {
		return nil
	}
	return &p.sp
}

// Lease is one address a runner-hosted conversation's CLI reaches the proxy by (the key in its base), carried from one
// node process to the next with the runner: the CLI keeps its environment. Only the handover record reads it, as JSON.
type Lease struct {
	key     string
	command string
	space   bool
	remote  bool
}

// leaseRecord is a Lease in the handover record.
type leaseRecord struct {
	Key     string `json:"key"`
	Command string `json:"command"`
	Space   bool   `json:"space,omitempty"`
	Remote  bool   `json:"remote,omitempty"`
}

func (l Lease) MarshalJSON() ([]byte, error) {
	return json.Marshal(leaseRecord{l.key, l.command, l.space, l.remote})
}

func (l *Lease) UnmarshalJSON(b []byte) error {
	var r leaseRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	*l = Lease{r.Key, r.Command, r.Space, r.Remote}
	return nil
}

// LeasesOf is every address opened for session's process.
func (p *Proxy) LeasesOf(session string) []Lease {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Lease
	for key, gk := range p.keys {
		if gk.session == session {
			out = append(out, Lease{key: key, command: gk.command, space: gk.space, remote: gk.remote})
		}
	}
	slices.SortFunc(out, func(a, b Lease) int { return strings.Compare(a.key, b.key) })
	return out
}

// RestoreLeases opens again, under the same keys, the addresses an earlier node process gave session's process, and
// returns what takes them back when that process ends. A key already in use is never taken over.
func (p *Proxy) RestoreLeases(session string, leases []Lease) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ensureListenerLocked(); err != nil {
		return func() {}, err
	}
	var keys []string
	for _, l := range leases {
		if l.key == "" || l.command == "" {
			continue
		}
		if _, taken := p.keys[l.key]; taken {
			continue
		}
		p.keys[l.key] = gateKey{command: l.command, session: session, space: l.space, remote: l.remote}
		if l.space {
			if p.spaces == nil {
				p.spaces = map[string]struct{}{}
			}
			p.spaces[session] = struct{}{}
		}
		if l.remote {
			if p.remotes == nil {
				p.remotes = map[string]struct{}{}
			}
			p.remotes[session] = struct{}{}
		}
		keys = append(keys, l.key)
	}
	return func() {
		p.mu.Lock()
		for _, k := range keys {
			if gk, ok := p.keys[k]; ok && gk.session == session {
				delete(p.keys, k)
			}
		}
		p.mu.Unlock()
	}, nil
}
