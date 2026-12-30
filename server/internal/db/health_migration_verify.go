package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// HealthMigrationFactSummary is the normalized business-fact evidence for one verification domain. Source and target
// are accumulated independently: source comes from deterministic converter output over frozen legacy rows, target
// from rows decoded out of extension_records. No converter-reported count or digest is used for the verdict.
type HealthMigrationFactSummary struct {
	Rows             int64  `json:"rows"`
	Deleted          int64  `json:"deleted"`
	SeqMax           int64  `json:"seq_max"`
	AmountTenths     int64  `json:"amount_tenths"`
	WeightHundredths int64  `json:"weight_hundredths"`
	Reps             int64  `json:"reps"`
	Samples          int64  `json:"samples"`
	MinTime          string `json:"min_time,omitempty"`
	MaxTime          string `json:"max_time,omitempty"`
	Digest           string `json:"digest"`
}

// HealthMigrationDomainReport compares the two independently accumulated sides for one of the ten verification
// domains. The storage domain is represented by Heads and TargetDigest instead.
type HealthMigrationDomainReport struct {
	Domain string                     `json:"domain"`
	Source HealthMigrationFactSummary `json:"source"`
	Target HealthMigrationFactSummary `json:"target"`
	Match  bool                       `json:"match"`
}

// HealthMigrationVerificationReadback is the complete nondata verdict input.
type HealthMigrationVerificationReadback struct {
	Domains      []HealthMigrationDomainReport `json:"domains"`
	Heads        []HealthMigrationHead         `json:"heads"`
	TargetDigest string                        `json:"target_digest"`
	RecordCount  int64                         `json:"record_count"`
	OrphanRows   int64                         `json:"orphan_rows"`
}

type healthFactAccumulator struct {
	summary HealthMigrationFactSummary
	hash    hash.Hash
	minNano int64
	maxNano int64
	hasTime bool
}

func newHealthFactAccumulator() *healthFactAccumulator {
	return &healthFactAccumulator{hash: sha256.New()}
}

func healthNormalizeValue(raw []byte) ([]byte, error) {
	if !json.Valid(raw) {
		// A few name indexes intentionally store the raw exercise id rather than JSON. They are still compared by
		// exact bytes and sort key.
		return append([]byte(nil), raw...), nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return normalized, nil
}

func healthJSONNumber(object map[string]any, key string) int64 {
	value, ok := object[key]
	if !ok {
		return 0
	}
	switch number := value.(type) {
	case json.Number:
		n, _ := number.Int64()
		return n
	case float64:
		return int64(number)
	default:
		return 0
	}
}

func healthNestedObject(object map[string]any, key string) map[string]any {
	nested, _ := object[key].(map[string]any)
	return nested
}

func healthEventTimes(collection string, object map[string]any) []string {
	var keys []string
	switch collection {
	case "entries", "strength_sets":
		keys = []string{"at"}
	case "strength_workouts":
		keys = []string{"start", "end"}
	case "strength_drafts", "strength_plans":
		keys = []string{"updated_at"}
	case "archive_samples":
		keys = []string{"start", "end", "received_at"}
	case "archive_batches":
		keys = []string{"received_at"}
	case "devices_tells", "devices_clients":
		keys = []string{"received_at", "updated_at"}
	case "devices_workouts":
		keys = []string{"accepted_at"}
	default:
		keys = []string{"updated_at"}
	}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if text, ok := object[key].(string); ok && text != "" {
			out = append(out, text)
		}
	}
	if progress := healthNestedObject(object, "progress"); progress != nil {
		for _, key := range []string{"last_batch_at", "complete_at"} {
			if text, ok := progress[key].(string); ok && text != "" {
				out = append(out, text)
			}
		}
	}
	return out
}

func (a *healthFactAccumulator) observe(collection, key string, seq int64, sortKey, value []byte, normalized []byte) {
	a.summary.Rows++
	if seq > a.summary.SeqMax {
		a.summary.SeqMax = seq
	}
	_, _ = a.hash.Write([]byte("health-fact-v1\x00"))
	writeHealthHashedBytes(a.hash, []byte(collection))
	writeHealthHashedBytes(a.hash, []byte(key))
	var seqBytes [8]byte
	// Only ordered collections pass a nonzero normalized seq; other collections deliberately ignore host allocation.
	seqBytes[0] = byte(seq >> 56)
	seqBytes[1] = byte(seq >> 48)
	seqBytes[2] = byte(seq >> 40)
	seqBytes[3] = byte(seq >> 32)
	seqBytes[4] = byte(seq >> 24)
	seqBytes[5] = byte(seq >> 16)
	seqBytes[6] = byte(seq >> 8)
	seqBytes[7] = byte(seq)
	_, _ = a.hash.Write(seqBytes[:])
	writeHealthHashedBytes(a.hash, sortKey)
	writeHealthHashedBytes(a.hash, normalized)

	decoder := json.NewDecoder(bytes.NewReader(normalized))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return // raw non-JSON index: count/digest still cover it
	}
	deleted := false
	if text, ok := object["deleted_at"].(string); ok && text != "" {
		deleted = true
	}
	if text, ok := object["op"].(string); ok && text == "delete" {
		deleted = true
	}
	if deleted {
		a.summary.Deleted++
	}
	a.summary.AmountTenths += healthJSONNumber(object, "amount_tenths")
	a.summary.WeightHundredths += healthJSONNumber(object, "weight_hundredths")
	a.summary.Reps += healthJSONNumber(object, "reps")
	a.summary.Samples += healthJSONNumber(object, "samples")
	if progress := healthNestedObject(object, "progress"); progress != nil {
		a.summary.Samples += healthJSONNumber(progress, "samples")
	}
	for _, text := range healthEventTimes(collection, object) {
		parsed, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			continue
		}
		nano := parsed.UTC().UnixNano()
		if !a.hasTime || nano < a.minNano {
			a.minNano = nano
		}
		if !a.hasTime || nano > a.maxNano {
			a.maxNano = nano
		}
		a.hasTime = true
	}
}

func (a *healthFactAccumulator) finish() HealthMigrationFactSummary {
	a.summary.Digest = hex.EncodeToString(a.hash.Sum(nil))
	if a.hasTime {
		a.summary.MinTime = time.Unix(0, a.minNano).UTC().Format(time.RFC3339Nano)
		a.summary.MaxTime = time.Unix(0, a.maxNano).UTC().Format(time.RFC3339Nano)
	}
	return a.summary
}

type healthVerificationCursor struct {
	expected []HealthMigrationSeedOp
	index    int
}

// VerifyHealthMigrationTarget reads committed target rows independently in collection/key order and compares them with
// the expected frozen-source conversion. It also recomputes every head and checks ordered high-water marks. The
// expected slice is sorted in place by (collection,key). The source tables are compared directly as well, because the
// conversion cannot vouch for rows it left out; reports are the frozen digests of the accepted workout reports.
func (d *DB) VerifyHealthMigrationTarget(ctx context.Context, migrationID string, expected []HealthMigrationSeedOp,
	domainByCollection map[string]string, watermarks map[string]int64, reports map[string][32]byte) (*HealthMigrationVerificationReadback, error) {
	run, err := d.HealthMigrationRun(ctx, migrationID)
	if err != nil {
		return nil, err
	}
	sort.Slice(expected, func(i, j int) bool {
		if expected[i].Collection != expected[j].Collection {
			return expected[i].Collection < expected[j].Collection
		}
		return expected[i].Key < expected[j].Key
	})
	for i := 1; i < len(expected); i++ {
		if expected[i-1].Collection == expected[i].Collection && expected[i-1].Key == expected[i].Key {
			return nil, fmt.Errorf("%w: duplicate expected %s/%s", ErrHealthMigrationVerification,
				expected[i].Collection, expected[i].Key)
		}
	}
	source := map[string]*healthFactAccumulator{}
	target := map[string]*healthFactAccumulator{}
	domainFor := func(collection string) (string, error) {
		domain := domainByCollection[collection]
		if domain == "" {
			return "", fmt.Errorf("%w: no verification domain for %s", ErrHealthMigrationVerification, collection)
		}
		return domain, nil
	}
	for _, op := range expected {
		domain, err := domainFor(op.Collection)
		if err != nil {
			return nil, err
		}
		if source[domain] == nil {
			source[domain] = newHealthFactAccumulator()
			target[domain] = newHealthFactAccumulator()
		}
		normalized, err := healthNormalizeValue(op.Value)
		if err != nil {
			return nil, err
		}
		seq := int64(0)
		if healthOrderedSeqCollection(op.Collection) {
			seq = op.SourceSeq
		}
		source[domain].observe(op.Collection, op.Key, seq, op.SortKey, op.Value, normalized)
	}

	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	// A long history takes longer than one interactive query may.
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '0'`); err != nil {
		return nil, err
	}
	var authorityState string
	var authorityEpoch int64
	if err := tx.QueryRow(ctx, `SELECT state,epoch FROM health_authority WHERE singleton=1`).
		Scan(&authorityState, &authorityEpoch); err != nil {
		return nil, err
	}
	if authorityState != HealthAuthorityFrozen || authorityEpoch != run.Epoch {
		return nil, ErrHealthMigrationConflict
	}
	headRows, err := tx.Query(ctx, `SELECT collection,high_seq,row_count,used_bytes
		FROM extension_record_heads WHERE space_id=$1 ORDER BY collection`, run.Target.SpaceID)
	if err != nil {
		return nil, err
	}
	heads := map[string]HealthMigrationHead{}
	headOrder := make([]string, 0)
	for headRows.Next() {
		var head HealthMigrationHead
		if err := headRows.Scan(&head.Collection, &head.HighSeq, &head.RowCount, &head.UsedBytes); err != nil {
			headRows.Close()
			return nil, err
		}
		heads[head.Collection] = head
		headOrder = append(headOrder, head.Collection)
	}
	if err := headRows.Err(); err != nil {
		headRows.Close()
		return nil, err
	}
	headRows.Close()

	actualCounts := map[string]int64{}
	actualBytes := map[string]int64{}
	actualMaxSeq := map[string]int64{}
	expectedCounts := map[string]int64{}
	expectedBytes := map[string]int64{}
	expectedNextSeq := map[string]int64{}
	for _, op := range expected {
		expectedCounts[op.Collection]++
		expectedBytes[op.Collection] += recordStoredBytes(op.Key, op.SortKey, op.Value)
		if !healthOrderedSeqCollection(op.Collection) {
			expectedNextSeq[op.Collection]++
		}
	}
	targetDigest := [32]byte{}
	cursor := healthVerificationCursor{expected: expected}
	rows, err := tx.Query(ctx, `SELECT collection,record_key,seq,sort_key,value_bytes FROM extension_records
		WHERE space_id=$1 ORDER BY collection,record_key`, run.Target.SpaceID)
	if err != nil {
		return nil, err
	}
	var recordCount int64
	for rows.Next() {
		var collection, key string
		var seq int64
		var sortKey, value []byte
		if err := rows.Scan(&collection, &key, &seq, &sortKey, &value); err != nil {
			rows.Close()
			return nil, err
		}
		if cursor.index >= len(cursor.expected) {
			rows.Close()
			return nil, fmt.Errorf("%w: extra target row in %s", ErrHealthMigrationVerification, collection)
		}
		want := cursor.expected[cursor.index]
		if want.Collection != collection || want.Key != key {
			rows.Close()
			return nil, fmt.Errorf("%w: target key mismatch in %s", ErrHealthMigrationVerification, collection)
		}
		if !bytes.Equal(want.SortKey, sortKey) {
			rows.Close()
			return nil, fmt.Errorf("%w: sort key mismatch in %s", ErrHealthMigrationVerification, collection)
		}
		normalizedWant, err := healthNormalizeValue(want.Value)
		if err != nil {
			rows.Close()
			return nil, err
		}
		normalizedGot, err := healthNormalizeValue(value)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("%w: invalid target value in %s: %v", ErrHealthMigrationVerification, collection, err)
		}
		if !bytes.Equal(normalizedWant, normalizedGot) {
			rows.Close()
			return nil, fmt.Errorf("%w: value mismatch in %s", ErrHealthMigrationVerification, collection)
		}
		normalizedSeq := int64(0)
		if healthOrderedSeqCollection(collection) {
			if seq != want.SourceSeq {
				rows.Close()
				return nil, fmt.Errorf("%w: seq mismatch in %s", ErrHealthMigrationVerification, collection)
			}
			normalizedSeq = seq
		}
		domain, err := domainFor(collection)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if target[domain] == nil {
			target[domain] = newHealthFactAccumulator()
		}
		target[domain].observe(collection, key, normalizedSeq, sortKey, value, normalizedGot)
		actualCounts[collection]++
		actualBytes[collection] += recordStoredBytes(key, sortKey, value)
		if seq > actualMaxSeq[collection] {
			actualMaxSeq[collection] = seq
		}
		recordDigest := healthRecordDigest(collection, key, seq, sortKey, value)
		targetDigest = advanceHealthTargetDigest(targetDigest, recordDigest)
		recordCount++
		cursor.index++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if cursor.index != len(cursor.expected) {
		return nil, fmt.Errorf("%w: %d expected records missing", ErrHealthMigrationVerification, len(cursor.expected)-cursor.index)
	}

	for _, collection := range headOrder {
		head := heads[collection]
		if head.RowCount != actualCounts[collection] || head.UsedBytes != actualBytes[collection] {
			return nil, fmt.Errorf("%w: head accounting mismatch in %s", ErrHealthMigrationVerification, collection)
		}
		if head.HighSeq < actualMaxSeq[collection] {
			return nil, fmt.Errorf("%w: high water below actual seq in %s", ErrHealthMigrationVerification, collection)
		}
		if healthOrderedSeqCollection(collection) {
			if head.HighSeq != watermarks[collection] {
				return nil, fmt.Errorf("%w: frozen high water mismatch in %s", ErrHealthMigrationVerification, collection)
			}
		} else if head.HighSeq != head.RowCount || actualMaxSeq[collection] != head.RowCount {
			return nil, fmt.Errorf("%w: non-ordered sequence allocation is not contiguous in %s",
				ErrHealthMigrationVerification, collection)
		}
	}
	for collection := range actualCounts {
		if _, ok := heads[collection]; !ok {
			return nil, fmt.Errorf("%w: orphan records without head in %s", ErrHealthMigrationVerification, collection)
		}
	}

	expectedHeadMap := map[string]HealthMigrationHead{}
	for collection, count := range expectedCounts {
		highSeq := expectedNextSeq[collection]
		if healthOrderedSeqCollection(collection) {
			highSeq = watermarks[collection]
		}
		expectedHeadMap[collection] = HealthMigrationHead{Collection: collection, HighSeq: highSeq,
			RowCount: count, UsedBytes: expectedBytes[collection]}
	}
	for _, collection := range healthMigrationOrderedCollections {
		if _, ok := expectedHeadMap[collection]; !ok {
			expectedHeadMap[collection] = HealthMigrationHead{Collection: collection, HighSeq: watermarks[collection]}
		}
	}
	if len(expectedHeadMap) != len(heads) {
		return nil, fmt.Errorf("%w: unexpected target collection head", ErrHealthMigrationVerification)
	}
	for collection, want := range expectedHeadMap {
		if got, ok := heads[collection]; !ok || got != want {
			return nil, fmt.Errorf("%w: head tuple mismatch in %s", ErrHealthMigrationVerification, collection)
		}
	}

	domains := make([]string, 0, len(source))
	for domain := range source {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	domainReports := make([]HealthMigrationDomainReport, 0, len(domains)+2)
	for _, domain := range domains {
		sourceSummary := source[domain].finish()
		targetSummary := target[domain].finish()
		domainReports = append(domainReports, HealthMigrationDomainReport{
			Domain: domain, Source: sourceSummary, Target: targetSummary, Match: sourceSummary == targetSummary,
		})
	}
	headList := make([]HealthMigrationHead, 0, len(headOrder))
	for _, collection := range headOrder {
		headList = append(headList, heads[collection])
	}
	expectedList := make([]HealthMigrationHead, 0, len(expectedHeadMap))
	for _, head := range expectedHeadMap {
		expectedList = append(expectedList, head)
	}
	sort.Slice(expectedList, func(i, j int) bool { return expectedList[i].Collection < expectedList[j].Collection })
	sourceStorage := HealthMigrationFactSummary{Rows: int64(len(expected)), Digest: healthStorageHeadsDigest(expectedList)}
	targetStorage := HealthMigrationFactSummary{Rows: recordCount, Digest: healthStorageHeadsDigest(headList)}
	for _, head := range expectedList {
		if head.HighSeq > sourceStorage.SeqMax {
			sourceStorage.SeqMax = head.HighSeq
		}
	}
	for _, head := range headList {
		if head.HighSeq > targetStorage.SeqMax {
			targetStorage.SeqMax = head.HighSeq
		}
	}
	domainReports = append(domainReports, HealthMigrationDomainReport{Domain: "storage",
		Source: sourceStorage, Target: targetStorage, Match: sourceStorage == targetStorage})
	sourceRows, err := checkHealthImportedSource(ctx, tx, run.Target.SpaceID, reports)
	if err != nil {
		return nil, err
	}
	domainReports = append(domainReports, sourceRows)
	return &HealthMigrationVerificationReadback{
		Domains: domainReports, Heads: headList, TargetDigest: hex.EncodeToString(targetDigest[:]),
		RecordCount: recordCount, OrphanRows: 0,
	}, nil
}

func healthStorageHeadsDigest(heads []HealthMigrationHead) string {
	raw, _ := json.Marshal(heads)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

// ParseHealthMigrationTargetDigest decodes the stored hex digest used by recovery manifests.
func ParseHealthMigrationTargetDigest(text string) ([32]byte, error) {
	var out [32]byte
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != sha256.Size {
		return out, fmt.Errorf("invalid target digest")
	}
	copy(out[:], raw)
	return out, nil
}

// FormatHealthMigrationSeq is a small diagnostic helper kept out of logs unless explicitly needed.
func FormatHealthMigrationSeq(seq int64) string { return strconv.FormatInt(seq, 10) }
