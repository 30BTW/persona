package memoryhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/negotiation"
	"github.com/nwverse/persona/server/internal/extmgr/memoryrpc"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const ContractVersion = 2

type memoryProcessCaller struct {
	proc       *host.Proc
	generation uint64
}

func (c memoryProcessCaller) Call(ctx context.Context, method string, params, out any) error {
	return c.proc.CallInRun(ctx, c.generation, method, params, out)
}

func (t *Tracker) processCaller(hp Runtime, id string, ctx context.Context) (Caller, uint64, negotiation.Set, error) {
	if t.openCaller != nil {
		caller := t.openCaller(id)
		if caller == nil {
			return nil, 0, nil, host.ErrNotRunning
		}
		var capabilities negotiation.Set
		if hp != nil && hp.MemoryProcess() != nil {
			result, _ := hp.MemoryProcess().Result()
			capabilities = result.HostCapabilities
		}
		return caller, t.procGeneration(hp), capabilities, nil
	}
	if hp == nil || hp.MemoryProcess() == nil {
		return nil, 0, nil, host.ErrNotRunning
	}
	p := hp.MemoryProcess()
	gen := p.Generation()
	if gen == 0 {
		state, _ := p.Status()
		if !p.Spec().OnCall && state != host.StateStarting {
			return nil, 0, nil, host.ErrNotRunning
		}
		release := p.Hold()
		defer release()
		if err := p.Wait(ctx); err != nil {
			return nil, 0, nil, err
		}
		gen = p.Generation()
	}
	res, ok := p.Result()
	if !ok || gen == 0 || p.Generation() != gen {
		return nil, 0, nil, ErrSourceChanged
	}
	return memoryProcessCaller{proc: p, generation: gen}, gen, res.HostCapabilities, nil
}

type EntriesV2 = ext.MemoryEntriesParams

func memoryAudience(space string, private bool) string {
	if space != "" && space != "main" {
		if id, ok := strings.CutPrefix(space, "guest-"); ok {
			return "guest:" + id
		}
		return "space:" + space
	}
	if private {
		return ext.MemoryScopeOwner
	}
	return ext.MemoryScopeWorker
}

var errSharedProjectsUnsupported = errors.New("shared project read unsupported")

type memoryV2Caller struct {
	Caller
	dataset              string
	answerMost           int
	includeAssistantOnly bool
}

func (c memoryV2Caller) Call(ctx context.Context, method string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	project := ""
	if len(p.Projects) == 1 {
		project = p.Projects[0]
	}
	private := c.includeAssistantOnly && mainSpace(p.Space) == ""
	visibility := ext.MemoryShared
	if private {
		visibility = ext.MemoryPrivate
	}
	err := c.Caller.Call(ctx, method, EntriesV2{
		Scope: memoryAudience(p.Space, private), Project: project, Visibility: visibility,
		MemoryEntriesParams: p, ContractVersion: ContractVersion, Dataset: c.dataset,
		IncludeAssistantOnly: private,
	}, out)
	if err != nil {
		var remote *rpc.Error
		if p.AllSharedProjects && p.After == "" && errors.As(err, &remote) && remote.Code == wire.ErrorCodeUnsupported {
			return errSharedProjectsUnsupported
		}
		return err
	}
	raw := *out.(*json.RawMessage)
	if len(raw) > c.answerMost {
		return ErrMemoryResponseTooLarge
	}
	var ack struct {
		Version int    `json:"contract_version"`
		Dataset string `json:"dataset_id"`
	}
	if err := json.Unmarshal(raw, &ack); err != nil {
		return errors.New("invalid memory contract response")
	}
	if ack.Version != ContractVersion || ack.Dataset != c.dataset {
		return errors.New("memory response does not match its negotiated contract or dataset")
	}
	if p.AllSharedProjects {
		var grant struct {
			AllSharedProjects bool `json:"all_shared_projects"`
		}
		if json.Unmarshal(raw, &grant) != nil || !grant.AllSharedProjects {
			return errors.New("shared project read not acknowledged")
		}
	}
	return nil
}

func readMemoryEngine(ctx context.Context, caller Caller, capabilities negotiation.Set, b MemoryReadBounds, binding Binding, scene memorySceneRead, r *MemorySourceRead) bool {
	n := capabilities.Negotiate(negotiation.Request{
		Capability: negotiation.MemoryEntriesContract, Contribution: binding.Contribution, Method: extwire.MethodMemoryEntries,
		MaxVersion: ContractVersion, MaxDeadlineMS: b.CallTimeout.Milliseconds(),
	})
	if n.Version != ContractVersion {
		r.Err = ErrReadNotGranted
		return false
	}
	if n.DeadlineMS > 0 {
		b.CallTimeout = min(b.CallTimeout, time.Duration(n.DeadlineMS)*time.Millisecond)
	}
	p := scene.MemoryEntriesParams
	memoryrpc.PrepareSceneParams(&p, binding.Contribution)
	if !binding.ShareQuery {
		p.Query, p.Projects, p.AllSharedProjects = "", nil, false
	}
	if p.AllSharedProjects && (scene.includeAssistantOnly || mainSpace(p.Space) != "" || len(p.Projects) != 0 || p.Query == "") {
		r.Err = ErrReadNotGranted
		return false
	}
	v2 := memoryV2Caller{Caller: caller, dataset: binding.Dataset, answerMost: b.AnswerMost, includeAssistantOnly: scene.includeAssistantOnly}
	// Legacy v2 peers ignore unknown fields. Keep their full deadline for
	// the original scoped request instead of probing with a global read.
	legacy := p.AllSharedProjects && !n.AllSharedProjects
	if !legacy {
		r.Pages, r.Err = readMemoryQuery(ctx, v2, &p, b, &r.Drops)
	}
	if legacy || errors.Is(r.Err, errSharedProjectsUnsupported) && ctx.Err() == nil {
		p.AllSharedProjects = false
		if b.WorkerFallbackProject != "" {
			p.Projects = []string{b.WorkerFallbackProject}
		}
		r.Pages, r.Err = readMemoryQuery(ctx, v2, &p, b, &r.Drops)
	}
	r.SceneMatched = r.Err == nil && strings.TrimSpace(p.Query) != ""
	return true
}
