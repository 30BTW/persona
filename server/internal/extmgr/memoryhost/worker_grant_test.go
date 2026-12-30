package memoryhost

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension/negotiation"
	"github.com/nwverse/persona/server/internal/extwire"
)

func TestReviewHost(t *testing.T) {
	caps := negotiation.Set{{Name: negotiation.MemoryEntriesContract, Methods: []negotiation.Method{{Name: extwire.MethodMemoryEntries, Contribution: "memory", Version: ContractVersion}}}}
	for _, mode := range []string{"timeout", "error", "lostAck", "oldSlow", "oldNoProject", "forgedAck", "offMalformed"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := memoryTestBounds()
				b.WorkerFallbackProject = "atlas"
				b.CallTimeout = 200 * time.Millisecond
				p := wire.MemoryEntriesParams{Query: "gate", AllSharedProjects: true}
				caps[0].Methods[0].AllSharedProjects = mode != "oldSlow" && mode != "oldNoProject"
				if mode == "oldNoProject" {
					b.WorkerFallbackProject = ""
				}
				if mode == "forgedAck" || mode == "offMalformed" {
					p.AllSharedProjects = false
					p.Projects = []string{"atlas"}
				}
				calls := 0
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				caller := memoryEngineCaller(func(c context.Context, _ string, params, out any) error {
					calls++
					q := params.(EntriesV2)
					raw := json.RawMessage(`{"contract_version":2,"dataset_id":"test","entries":[],"tagged":true,"has_more":false}`)
					switch mode {
					case "timeout":
						<-c.Done()
						return c.Err()
					case "error":
						if !q.AllSharedProjects {
							t.Fatal(q)
						}
						if calls == 1 {
							return errors.New("service unavailable")
						}
					case "oldSlow":
						if q.AllSharedProjects || q.Project != "atlas" || len(q.Projects) != 1 || q.Projects[0] != "atlas" {
							t.Fatal(q)
						}
						*out.(*json.RawMessage) = json.RawMessage(`{"contract_version":2,"dataset_id":"test","entries":[{"id":"atlas","project":"atlas","visibility":"shared","source_ref":"project:atlas"}],"tagged":true,"has_more":false}`)
						<-time.After(60 * time.Millisecond)
						return c.Err()
					case "oldNoProject":
						if q.Project != "" || len(q.Projects) > 0 || q.AllSharedProjects {
							t.Fatal(q)
						}
					case "lostAck":
						if calls == 1 {
							raw = json.RawMessage(`{"contract_version":2,"dataset_id":"test","all_shared_projects":true,"entries":[],"tagged":true,"has_more":true,"after":"cursor"}`)
						}
					case "forgedAck":
						raw = json.RawMessage(`{"contract_version":2,"dataset_id":"test","all_shared_projects":true,"entries":[{"id":"beta","project":"beta","source_ref":"project:beta","visibility":"shared"}],"tagged":true,"has_more":false}`)
					case "offMalformed":
						raw = json.RawMessage(`{"contract_version":2,"dataset_id":"test","all_shared_projects":"unknown","entries":[],"tagged":true,"has_more":false}`)
					}
					*out.(*json.RawMessage) = raw
					return nil
				})
				var r MemorySourceRead
				readMemoryEngine(ctx, caller, caps, b, Binding{Contribution: "memory", Dataset: "test", ShareQuery: true}, memorySceneRead{MemoryEntriesParams: p}, &r)
				t.Logf("calls=%d pages=%d err=%v", calls, len(r.Pages), r.Err)
				switch mode {
				case "timeout", "error":
					if calls != 1 || r.Err == nil || len(r.Pages) != 0 {
						t.Error("retry or incomplete")
					}
				case "lostAck":
					if calls != 2 || r.Err == nil || len(r.Pages) != 0 {
						t.Error("partial delivery")
					}
				case "oldNoProject", "oldSlow":
					if calls != 1 || r.Err != nil || len(r.Pages) != 1 || r.Pages[0].AllSharedProjects {
						t.Fatal("unexpected legacy result", r)
					}
					if mode == "oldSlow" && (len(r.Pages[0].Entries) != 1 || r.Pages[0].Entries[0].ID != "atlas") {
						t.Fatal("lost task project", r)
					}
				default:
					if r.Err != nil || len(r.Pages) != 1 || len(r.Pages[0].Entries) != 0 || r.Pages[0].AllSharedProjects {
						t.Error("off changed")
					}
				}
			})
		})
	}
}
