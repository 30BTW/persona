package outboundcomposeadapt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/outboundcompose"
)

const (
	telemetryFileName  = "outbound_compose.jsonl"
	telemetryRotateMax = 20 << 20 // 20 MiB bounded rotating JSONL
)

// LogAndFileSink writes strictly anonymous ComposeOutcome records to the assistant's structured
// server log and, when dir is non-empty, appends compact anonymous JSONL lines to a 0600 rotating
// file (max 20 MiB). Zero raw prose, snippet text, URLs, or raw entity/account IDs are persisted.
type LogAndFileSink struct {
	mu   sync.Mutex
	logf func(format string, args ...any)
	dir  string
}

// NewLogAndFileSink constructs an anonymous TelemetrySink. Passing an empty dir disables file
// persistence and emits structured log lines only.
func NewLogAndFileSink(dir string, logf func(format string, args ...any)) *LogAndFileSink {
	return &LogAndFileSink{
		dir:  strings.TrimSpace(dir),
		logf: logf,
	}
}

// RecordComposeOutcome implements outboundcompose.TelemetrySink.
func (s *LogAndFileSink) RecordComposeOutcome(outcome outboundcompose.ComposeOutcome) {
	if s == nil {
		return
	}
	if s.logf != nil {
		s.logf("outboundcompose: %s", outcome.FormatLogFields())
	}
	if s.dir == "" {
		return
	}
	raw, err := json.Marshal(outcome)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	s.appendJSONL(raw)
}

func (s *LogAndFileSink) appendJSONL(line []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(s.dir, telemetryFileName)
	backup := path + ".1"
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return
		}
		if info.Size()+int64(len(line)) > telemetryRotateMax {
			if binfo, berr := os.Lstat(backup); berr == nil && binfo.Mode()&os.ModeSymlink != 0 {
				return
			}
			if err := os.Rename(path, backup); err != nil {
				return
			}
		}
	} else if !os.IsNotExist(err) {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	if fi, serr := f.Stat(); serr != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
}
