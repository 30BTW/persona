package main

import "time"

type coverageScan struct {
	Reported   int    `json:"reported"`
	Unique     int    `json:"unique"`
	Pages      int    `json:"pages"`
	Duplicates int    `json:"duplicates"`
	Complete   bool   `json:"complete"`
	Issue      string `json:"issue,omitempty"`
}

func (d timelineData) coverage() coverageScan {
	scan := coverageScan{Reported: *d.version.Size, Unique: len(d.items), Pages: d.pages, Duplicates: d.duplicates}
	stamp, err := time.Parse(time.RFC3339Nano, d.version.Updated)
	switch {
	case d.limited:
		scan.Issue = "page_limit"
	case d.duplicates > 0:
		scan.Issue = "duplicate_records"
	case err != nil || stamp.IsZero():
		scan.Issue = "unknown_update_time"
	case len(d.items) != *d.version.Size:
		scan.Issue = "count_mismatch"
	default:
		scan.Complete = true
	}
	return scan
}

type assetDifference struct {
	ID       string `json:"asset_id"`
	Date     string `json:"local_date"`
	Kind     string `json:"type"`
	Favorite bool   `json:"favorite"`
}
