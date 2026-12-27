package main

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func reviewFile(id, bytes int64, sums ...string) folderEntry {
	item := folderEntry{ID: id, Bytes: bytes, ETag: "opaque", Checksums: map[string]string{}}
	for _, s := range sums {
		k, d, _ := strings.Cut(s, ":")
		item.Checksums[k] = d
	}
	return item
}

func reviewDirectory(id int64) folderEntry {
	return folderEntry{ID: id, ETag: "folder", Directory: true}
}

func TestFolderReviewSeparatesCoverageIdentityAndStoredEvidence(t *testing.T) {
	a := folderTree{Root: reviewDirectory(1), Listed: 1, Entries: map[string]folderEntry{
		"private only.txt":     reviewFile(3, 80),
		"docs":                 reviewDirectory(4),
		"clash":                reviewDirectory(5),
		"size":                 reviewFile(6, 9),
		"no sums":              reviewFile(7, 20),
		"different algorithms": reviewFile(8, 30, "SHA1:a"),
		"some disagree":        reviewFile(9, 40, "SHA256:a", "MD5:b"),
		"reported match":       reviewFile(10, 50, "SHA256:a", "MD5:b"),
		"not independent":      reviewFile(11, 60),
		"empty":                reviewFile(12, 0),
	}}
	b := folderTree{Root: reviewDirectory(2), Listed: 1, Entries: map[string]folderEntry{
		"target":               reviewFile(13, 70),
		"docs":                 reviewDirectory(14),
		"clash":                reviewFile(15, 5),
		"size":                 reviewFile(16, 10),
		"no sums":              reviewFile(17, 20),
		"different algorithms": reviewFile(18, 30, "SHA256:a"),
		"some disagree":        reviewFile(19, 40, "SHA256:a", "MD5:c"),
		"reported match":       reviewFile(20, 50, "SHA256:a", "SHA1:c"),
		"not independent":      reviewFile(11, 60),
		"empty":                reviewFile(22, 0),
	}}
	q := folderArgs{Source: "source", Target: "copy", Levels: 1, Section: "summary"}
	got, err := compareFolders(q, "account", a, b)
	if err != nil {
		t.Fatal(err)
	}
	want := folderCounts{Paths: 11, SourceOnly: 1, TargetOnly: 1, TypeConflict: 1, SizeMismatch: 1, Unverified: 3,
		ChecksumConflict: 1, ReportedMatch: 1, SameResource: 1, Directories: 1, MissingFiles: 1, ExtraFiles: 1, MissingBytes: 80, ExtraBytes: 70}
	if got.Counts != want || got.SharedFiles != 1 || got.Source.Files != 8 || got.Source.Folders != 2 || got.Target.Files != 9 ||
		got.Source.Bytes != 289 || got.Target.Bytes != 285 || len(got.Items) != 0 || len(got.Revision) != 64 {
		t.Fatal(got)
	}
	raw, _ := json.Marshal(got)
	for _, secret := range []string{"private only", "not independent", "reported match", "opaque", "SHA256", "account"} {
		if strings.Contains(string(raw), secret) {
			t.Error("summary contains private data", secret)
		}
	}
	q.Section, q.Revision = "all", got.Revision
	details, err := compareFolders(q, "account", a, b)
	if err != nil || details.Matches != 11 || len(details.Items) != 11 {
		t.Fatal(err, details)
	}
	byName := map[string]folderDifference{}
	for _, item := range details.Items {
		byName[item.Path] = item
	}
	if byName["private only.txt"].Kind != "source_only" || byName["clash"].Kind != "type_conflict" ||
		byName["some disagree"].Kind != "checksum_conflict" || byName["not independent"].Kind != "same_resource" ||
		byName["no sums"].Kind != "same_size_unverified" || byName["empty"].Kind != "same_size_unverified" ||
		byName["different algorithms"].Kind != "same_size_unverified" || byName["reported match"].Kind != "reported_match" ||
		!slices.Equal(byName["reported match"].Algorithms, []string{"SHA256"}) {
		t.Fatal(details)
	}
}

func TestFolderNamesAreExactAndDetailsAreBoundToBothTrees(t *testing.T) {
	a := folderTree{Root: reviewDirectory(1), Listed: 1, Entries: map[string]folderEntry{}}
	b := folderTree{Root: reviewDirectory(2), Listed: 1, Entries: map[string]folderEntry{}}
	for i := 0; i < 27; i++ {
		a.Entries[string(rune('A'+i))] = reviewFile(int64(10+i), 1)
	}
	b.Entries["a"] = reviewFile(108, 1)
	q := folderArgs{Source: "Main", Target: "Archive", Levels: 1, Section: "attention"}
	first, err := compareFolders(q, "home", a, b)
	if err != nil || first.Counts.SourceOnly != 27 || first.Counts.TargetOnly != 1 || first.Next != folderPageSize ||
		len(first.Items) != folderPageSize || first.Items[0].Path != "A" {
		t.Fatal(first, err)
	}
	q.Revision, q.Offset = first.Revision, first.Next
	second, err := compareFolders(q, "home", a, b)
	if err != nil || second.Counts != first.Counts || second.Items[0].Path == first.Items[0].Path ||
		second.Matches != 28 || len(second.Items)+len(first.Items) != 28 || second.Next != 0 {
		t.Fatal(second, err)
	}
	if repeated, err := compareFolders(q, "home", a, b); err != nil || !reflect.DeepEqual(repeated, second) {
		t.Fatal(err, repeated)
	}
	for _, kind := range []string{"account", "root", "entry", "levels", "paths", "reversed", "absent", "offset"} {
		t.Run(kind, func(t *testing.T) {
			req, left, right, account := q, a, b, "home"
			switch kind {
			case "account":
				account = "other"
			case "root":
				left.Root.ETag = "root edit"
			case "entry":
				right.Entries = map[string]folderEntry{"a": reviewFile(109, 1)}
			case "levels":
				req.Levels = 2
			case "paths":
				req.Target = "Elsewhere"
			case "reversed":
				left, right = right, left
			case "absent":
				req.Revision = ""
			case "offset":
				req.Offset = 100
			}
			if page, err := compareFolders(req, account, left, right); err == nil || len(page.Items) != 0 {
				t.Fatal(page, err)
			}
		})
	}
	b.Entries["huge"] = reviewFile(1001, math.MaxInt64)
	if _, err := compareFolders(folderArgs{Section: "summary"}, "home", a, b); err == nil {
		t.Fatal("overflowing byte count")
	}
}

func TestSharedFileAtAnotherLocationDoesNotResolveMissingPath(t *testing.T) {
	entry := reviewFile(3, 42)
	a := folderTree{Root: reviewDirectory(1), Listed: 1, Entries: map[string]folderEntry{"original.txt": entry}}
	b := folderTree{Root: reviewDirectory(2), Listed: 1, Entries: map[string]folderEntry{"different.txt": entry}}
	if err := checkTreeIdentities(a, b); err != nil {
		t.Fatal(err)
	}
	r, err := compareFolders(folderArgs{Levels: 1, Section: "summary"}, "account", a, b)
	if err != nil || r.SharedFiles != 1 || r.Counts.SameResource != 0 || r.Counts.MissingFiles != 1 ||
		r.Counts.ExtraFiles != 1 || r.Counts.ReportedMatch != 0 {
		t.Fatal(r, err)
	}
}
