package usagezst

import (
	"io"
	"os"
	"time"
)

// LedgerEngine adapts the compressed-rollout readers to the ledger's ZstEngine
// port. The ledger package defines the interface; these methods match it
// structurally and the open function type is the same alias.
type LedgerEngine struct{}

func (LedgerEngine) IsZst(path string) bool { return IsZst(path) }

func (LedgerEngine) StartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (int64, int64) {
	return StartOffsetFrom(path, size, cutoff, small)
}

func (LedgerEngine) StreamLive(path string, size int64, open func(string) (*os.File, error),
	eachLine func(io.Reader, func([]byte)) int64, fn func([]byte)) (int64, bool) {
	return StreamLive(path, size, open, eachLine, fn)
}

func (LedgerEngine) FirstTime(b []byte) time.Time { return FirstTime(b) }

func (LedgerEngine) FirstCwd(b []byte) string { return FirstCwd(b) }
