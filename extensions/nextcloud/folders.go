package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
)

const (
	maxFolderLevels   = 4
	maxFolderListings = 8
	maxFolderItems    = 600
	// Fourteen maximum-length paths still fit the reply after JSON escaping.
	folderPageSize = 14
)

var (
	errFolderArgs    = errors.New("Choose two separate folders in your Nextcloud files, a depth of one to four and a valid review section.")
	errFolderListing = errors.New("Nextcloud did not return an unambiguous listing. Check access to both folders and try again.")
	errFolderLimit   = errors.New("Too many folders or files for one review. Choose a smaller folder or inspect fewer levels.")
	errFolderChanged = errors.New("The folder contents, account or review settings changed. Start a new comparison.")
)

// These fields belong to the snapshot and its revision. Neither storage
// IDs nor raw checksums, ETags or account roots appear in the report.
type folderEntry struct {
	ID        int64
	ETag      string
	Directory bool
	Bytes     int64
	Checksums map[string]string
}

type folderTree struct {
	Root    folderEntry
	Entries map[string]folderEntry
	Listed  int
	Pending int
}

type folderStats struct {
	Files   int   `json:"files"`
	Folders int   `json:"folders"`
	Bytes   int64 `json:"file_bytes"`
	Listed  int   `json:"listed_folders_including_root"`
	Pending int   `json:"folders_at_depth_limit"`
}

func (tree folderTree) totals() (folderStats, error) {
	totals := folderStats{Listed: tree.Listed, Pending: tree.Pending}
	for _, item := range tree.Entries {
		if item.Directory {
			totals.Folders++
			continue
		}
		if item.Bytes < 0 || totals.Bytes > math.MaxInt64-item.Bytes {
			return folderStats{}, errFolderListing
		}
		totals.Bytes += item.Bytes
		totals.Files++
	}
	return totals, nil
}

type folderCounts struct {
	Paths            int   `json:"paths"`
	Directories      int   `json:"folders_on_both_sides"`
	SourceOnly       int   `json:"source_only"`
	TargetOnly       int   `json:"target_only"`
	TypeConflict     int   `json:"type_conflict"`
	SameResource     int   `json:"same_resource"`
	SizeMismatch     int   `json:"size_mismatch"`
	ChecksumConflict int   `json:"checksum_conflict"`
	ReportedMatch    int   `json:"reported_match"`
	Unverified       int   `json:"same_size_unverified"`
	MissingFiles     int   `json:"missing_files"`
	MissingBytes     int64 `json:"missing_file_bytes"`
	ExtraFiles       int   `json:"extra_files"`
	ExtraBytes       int64 `json:"extra_file_bytes"`
}

type folderSide struct {
	Kind  string `json:"type"`
	Bytes *int64 `json:"bytes,omitempty"`
}

type folderDifference struct {
	Path       string      `json:"path"`
	Kind       string      `json:"kind"`
	Source     *folderSide `json:"source,omitempty"`
	Target     *folderSide `json:"target,omitempty"`
	Algorithms []string    `json:"shared_algorithms,omitempty"`
}

type folderReport struct {
	Levels           int                `json:"levels"`
	MetadataOnly     bool               `json:"metadata_only"`
	SharedFiles      int                `json:"shared_file_ids"`
	HasDeeperFolders bool               `json:"has_deeper_folders"`
	Source           folderStats        `json:"source"`
	Target           folderStats        `json:"target"`
	Counts           folderCounts       `json:"counts"`
	Revision         string             `json:"revision"`
	Section          string             `json:"section"`
	Matches          int                `json:"matches,omitempty"`
	Next             int                `json:"next_offset,omitempty"`
	Items            []folderDifference `json:"items,omitempty"`
}

func (e folderEntry) side() *folderSide {
	if e.ID == 0 {
		return nil
	}
	if e.Directory {
		return &folderSide{Kind: "folder"}
	}
	return &folderSide{Kind: "file", Bytes: &e.Bytes}
}

func (c *folderCounts) classify(left, right folderEntry) (string, []string) {
	c.Paths++
	switch {
	case left.ID == 0:
		c.TargetOnly++
		if !right.Directory {
			c.ExtraFiles++
			c.ExtraBytes += right.Bytes
		}
		return "target_only", nil
	case right.ID == 0:
		c.SourceOnly++
		if !left.Directory {
			c.MissingFiles++
			c.MissingBytes += left.Bytes
		}
		return "source_only", nil
	case left.Directory != right.Directory:
		c.TypeConflict++
		return "type_conflict", nil
	case left.Directory:
		c.Directories++
		return "folder", nil
	case left.ID == right.ID:
		c.SameResource++
		return "same_resource", nil
	case left.Bytes != right.Bytes:
		c.SizeMismatch++
		return "size_mismatch", nil
	}
	// A regular upload may supply a checksum that the server never
	// validates. Compare only common algorithms and never use the ETag
	// or a single positive match to override contrary evidence.
	var shared []string
	mismatch := false
	for algorithm, sum := range left.Checksums {
		if other, ok := right.Checksums[algorithm]; ok {
			shared = append(shared, algorithm)
			mismatch = mismatch || sum != other
		}
	}
	slices.Sort(shared)
	if mismatch {
		c.ChecksumConflict++
		return "checksum_conflict", shared
	}
	if len(shared) > 0 {
		c.ReportedMatch++
		return "reported_match", shared
	}
	c.Unverified++
	return "same_size_unverified", nil
}

func showFolderItem(section, kind string) bool {
	switch section {
	case "all":
		return true
	case "attention":
		return kind != "reported_match" && kind != "folder"
	case "unverified":
		return kind == "same_size_unverified" || kind == "same_resource"
	case "source_only", "target_only":
		return section == kind
	}
	return false
}

func compareFolders(q folderArgs, account string, a, b folderTree) (folderReport, error) {
	var none folderReport
	source, err := a.totals()
	if err != nil {
		return none, err
	}
	target, err := b.totals()
	if err != nil {
		return none, err
	}
	report := folderReport{Source: source, Target: target, Levels: q.Levels, Section: q.Section,
		HasDeeperFolders: source.Pending+target.Pending > 0, MetadataOnly: true}
	h := sha256.New()
	if err := json.NewEncoder(h).Encode([]any{"nextcloud-folder-review-v1", account, q.Source, q.Target, q.Levels, a, b}); err != nil {
		return none, errFolderListing
	}
	report.Revision = hex.EncodeToString(h.Sum(nil))
	if (q.Offset > 0 || q.Revision != "") && q.Revision != report.Revision {
		return none, errFolderChanged
	}
	paths := make([]string, 0, len(a.Entries)+len(b.Entries))
	shared := make(map[int64]bool, source.Files)
	for name, item := range a.Entries {
		paths = append(paths, name)
		if !item.Directory {
			shared[item.ID] = true
		}
	}
	for name, item := range b.Entries {
		if !item.Directory && shared[item.ID] {
			report.SharedFiles++
		}
		if _, ok := a.Entries[name]; !ok {
			paths = append(paths, name)
		}
	}
	slices.Sort(paths)
	for _, name := range paths {
		left, right := a.Entries[name], b.Entries[name]
		kind, algorithms := report.Counts.classify(left, right)
		if !showFolderItem(q.Section, kind) {
			continue
		}
		if report.Matches >= q.Offset && len(report.Items) < folderPageSize {
			report.Items = append(report.Items, folderDifference{Path: name, Kind: kind, Source: left.side(), Target: right.side(), Algorithms: algorithms})
		}
		report.Matches++
	}
	if q.Offset > 0 && q.Offset >= report.Matches {
		return none, errFolderChanged
	}
	if end := q.Offset + len(report.Items); end < report.Matches {
		report.Next = end
	}
	return report, nil
}
