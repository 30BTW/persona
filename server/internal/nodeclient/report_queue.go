package nodeclient

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// ReportQueuePath is the node-local transport spool, not authoritative task state.
func ReportQueuePath() string { return filepath.Join(identity.HomeDir(), "report-outbox") }

// DurableReportCall keeps a worker report until delivery is acknowledged or permanently refused.
// Only stable pane/thread bindings can be replayed: raw claimed session IDs are not credentials.
func DurableReportCall(ctx context.Context, req any, send Dialer) ([]byte, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var r Request
	if json.Unmarshal(raw, &r) != nil || r.Name != "report_to_supervisor" || r.Assistant || r.Guest || (r.Pane == "" && r.CodexThreadID == "") {
		return send(ctx, req)
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(r.Args, &args) != nil || args == nil {
		return send(ctx, req)
	}
	id := NewAttempt()
	args["report_id"], _ = json.Marshal(id)
	at := time.Now().UTC()
	args["reported_at"], _ = json.Marshal(at)
	r.Args, _ = json.Marshal(args)
	// Replay resolves this binding again through the node's own session registry and the manager's task scope.
	r.Kind, r.SessionID, r.LaunchKey = "cli.call", "", ""
	r.Input, _ = json.Marshal(reportCallerSnapshot())
	dir := ReportQueuePath()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	raw, _ = json.Marshal(r)
	tmp, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	path := filepath.Join(dir, id+".json")
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	line, err := send(ctx, r)
	if reportAcknowledged(line, err) {
		_ = os.Remove(path)
		return line, err
	}
	if reportPermanentlyRefused(line, err) {
		if err := deadLetterReport(path); err != nil {
			log.Printf("worker report %s: could not move to dead-letter: %v", id, err)
		}
		return line, nil
	}
	queued, _ := json.Marshal(proto.TextResult("Report saved in the local delivery queue; it has not reached the supervisor yet. The node will retry after reconnecting.", false))
	return queued, nil
}

func reportAcknowledged(line []byte, err error) bool {
	var res proto.ToolResult
	return err == nil && json.Unmarshal(line, &res) == nil && !res.IsError && len(res.Content) > 0
}

func reportPermanentlyRefused(line []byte, err error) bool {
	var res proto.ToolResult
	return err == nil && json.Unmarshal(line, &res) == nil && res.IsError &&
		res.ErrorKind != proto.ToolErrorUnavailable && res.ErrorKind != proto.ToolErrorRateLimited
}

func deadLetterReport(path string) error {
	dir := filepath.Join(filepath.Dir(path), "dead-letter")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := os.Rename(path, filepath.Join(dir, filepath.Base(path))); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // a concurrent call already settled the record
		}
		return err
	}
	log.Printf("worker report %s: permanently refused, moved to dead-letter", filepath.Base(path))
	return nil
}

// ReplayReports retries unsettled reports. Callers provide scoped delivery.
func ReplayReports(ctx context.Context, send Dialer) error {
	entries, err := os.ReadDir(ReportQueuePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	type queuedReport struct {
		path string
		req  Request
		at   time.Time
	}
	var reports []queuedReport
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(ReportQueuePath(), entry.Name())
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // a concurrent call already settled the record
		}
		if err != nil {
			return err
		}
		var req Request
		if json.Unmarshal(raw, &req) != nil || req.Name != "report_to_supervisor" || req.Assistant || req.Guest || req.Kind != "cli.call" {
			continue
		}
		var args struct {
			ReportedAt time.Time `json:"reported_at"`
		}
		_ = json.Unmarshal(req.Args, &args)
		reports = append(reports, queuedReport{path: path, req: req, at: args.ReportedAt})
	}
	// The hub's RuntimeAt guard rejects an older report after a newer one commits. Replay in occurrence order;
	// legacy records without a timestamp retain the filename order and go after timestamped reports.
	sort.SliceStable(reports, func(i, j int) bool {
		if reports[i].at.IsZero() != reports[j].at.IsZero() {
			return !reports[i].at.IsZero()
		}
		if reports[i].at.Equal(reports[j].at) {
			return filepath.Base(reports[i].path) < filepath.Base(reports[j].path)
		}
		return reports[i].at.Before(reports[j].at)
	})
	for _, report := range reports {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := send(ctx, report.req)
		if reportAcknowledged(line, err) {
			if err := os.Remove(report.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if reportPermanentlyRefused(line, err) {
			if err := deadLetterReport(report.path); err != nil {
				return err
			}
		}
	}
	return nil
}

// reportCallerProcess is a private transport snapshot, never a caller-supplied session credential.
type reportCallerProcess struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

func reportCallerSnapshot() []reportCallerProcess {
	var out []reportCallerProcess
	for pid, depth := os.Getpid(), 0; pid > 1 && depth < 64; depth++ {
		if start := procinfo.StartMark(pid); start != "" {
			out = append(out, reportCallerProcess{PID: pid, Start: start})
		}
		next, err := procinfo.Parent(pid)
		if err != nil || next <= 1 || next == pid {
			break
		}
		pid = next
	}
	return out
}

// ReportCallerLineage returns only original processes that still have the same OS start identity.
// Missing provenance or recycled PIDs must not turn a rejected Assistant call into an Agent call on replay.
func ReportCallerLineage(req Request) []int {
	var frames []reportCallerProcess
	if json.Unmarshal(req.Input, &frames) != nil || len(frames) > 64 {
		return nil
	}
	var out []int
	for _, frame := range frames {
		if frame.PID > 1 && frame.Start != "" && procinfo.StartMark(frame.PID) == frame.Start {
			out = append(out, frame.PID)
		}
	}
	return out
}
