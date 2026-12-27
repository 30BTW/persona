package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"strings"
)

func parseCoverage(raw json.RawMessage) (coverageQuery, error) {
	var fields map[string]json.RawMessage
	if err := decodeStrictObject(raw, 8192, &fields, true, "source_album", "selection_album", "time_zone", "from", "through", "section", "offset", "revision"); err != nil {
		return coverageQuery{}, errCoverage
	}
	for _, val := range fields {
		if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
			return coverageQuery{}, errCoverage
		}
	}
	q := coverageQuery{Zone: "UTC", Section: "days"}
	if json.Unmarshal(raw, &q) != nil || !validAssetID(q.Source) || !validAssetID(q.Selection) || strings.EqualFold(q.Source, q.Selection) {
		return coverageQuery{}, errCoverage
	}
	if (fields["from"] != nil || fields["through"] != nil) && (q.From == "" || q.Through == "") {
		return coverageQuery{}, errCoverage
	}
	switch q.Section {
	case "days", "source_only", "selection_only", "shared":
	default:
		return coverageQuery{}, errCoverage
	}
	if q.Offset < 0 || q.Offset >= 2*maxTimelinePages*albumAssetsMost || q.Offset%timelinePageSize != 0 || q.Offset != 0 && q.Revision == "" {
		return coverageQuery{}, errCoverage
	}
	if fields["revision"] != nil {
		if _, err := hex.DecodeString(q.Revision); err != nil || len(q.Revision) != 64 {
			return coverageQuery{}, errCoverage
		}
	}
	if !timelineZone(q.Zone) {
		return coverageQuery{}, errCoverage
	}
	return q, nil
}
