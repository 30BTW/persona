package historyadapt

import (
	"encoding/json"
)

// writeJSONFile writes v as JSON to path atomically (a temporary file renamed over it), 0600, its directory 0700.
func marshalJSONFile(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func writeJSONFile(path string, v any) error {
	raw, err := marshalJSONFile(v)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw)
}

func (c *historyAnchorsCache) residentAnchorCount() int {
	if c.lru != nil {
		return c.lru.entries
	}
	return len(c.Anchors)
}

func (c *historyAnchorsCache) residentAnchorBytes() int64 {
	if c.lru != nil {
		return c.lru.bytes
	}
	var total int64
	for _, a := range c.Anchors {
		total += estimateAnchorBytes(a)
	}
	return total
}

func (c *anchorSummaryCache) parseCount() int64 {
	return c.parses.Load()
}

func loadHistoryAnchorsWithLimits(data, source string, maxEntries int, maxBytes int64) (*historyAnchorsCache, error) {
	c, err := readHistoryAnchorsWithLimits(historyAnchorsPath(data, source), source, maxEntries, maxBytes)
	if err != nil {
		return nil, err
	}
	c.savedYears = cloneHistoryAnchorYears(c.Years)
	c.pendingAnchors = nil
	c.pendingAnchorIndex = make(map[historyAnchorKey]int)
	return c, nil
}
