package db

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The Health archive store's retained read path (docs/assistant/health-archive.md "Storage semantics"). The old module
// business writes and sample/status entry points are gone; the permanent history source reads legacy rows through
// HealthRecordHistory and the shared scan helpers below. Tables, columns and triggers remain untouched.

const healthArchiveColumns = `s.seq, s.uuid, s.revision, s.type, s.kind, s.start_at, s.end_at, s.tz, s.tz_source, s.value, s.value_label,
	s.unit, COALESCE(src.bundle_id, ''), COALESCE(src.name, ''), COALESCE(src.version, ''), COALESCE(dev.name, ''),
	COALESCE(dev.model, ''), COALESCE(dev.hardware, ''), COALESCE(dev.product_type, ''), s.metadata::text, s.extra::text,
	s.associations::text, s.stream_id, s.generation, s.received_at, s.deleted_at, s.delete_reason
	FROM health_archive_samples s
	LEFT JOIN health_archive_sources src ON src.id = s.source_id
	LEFT JOIN health_archive_devices dev ON dev.id = s.device_id`

func scanHealthArchive(row pgx.Row) (assistantwire.HealthArchiveSample, error) {
	var v assistantwire.HealthArchiveSample
	var seq int64
	var id, of, kind, tzSource, bundle, product, stream, reason string
	var start, end, deleted *time.Time
	var metadata, extra, associations *string
	var received time.Time
	if err := row.Scan(&seq, &id, &v.Revision, &of, &kind, &start, &end, &v.TZ, &tzSource, &v.Value, &v.ValueLabel, &v.Unit,
		&bundle, &v.SourceName, &v.SourceVer, &v.Device.Name, &v.Device.Model, &v.Device.Hardware, &product,
		&metadata, &extra, &associations, &stream, &v.Generation, &received, &deleted, &reason); err != nil {
		return v, err
	}
	v.Seq, v.UUID = assistantwire.HealthArchiveSeq(seq), assistantwire.HealthArchiveSampleUUID(id)
	v.Of, v.Class = assistantwire.HealthArchiveSampleType(of), assistantwire.HealthArchiveSampleKind(kind)
	v.TZSource, v.SourceBundle = assistantwire.HealthArchiveTZSource(tzSource), assistantwire.HealthArchiveBundleID(bundle)
	v.Device.ProductType, v.Stream = assistantwire.HealthArchiveProductType(product), assistantwire.HealthArchiveStreamID(stream)
	v.ReceivedAt, v.Op = assistantwire.HealthArchiveAt(received), assistantwire.HealthArchiveUpsert
	if start != nil {
		v.Start = assistantwire.HealthArchiveAt(*start)
	}
	if end != nil {
		v.End = assistantwire.HealthArchiveAt(*end)
	}
	if deleted != nil {
		v.Op, v.DeletedAt, v.Reason = assistantwire.HealthArchiveDelete, assistantwire.HealthArchiveAt(*deleted), assistantwire.HealthArchiveDeleteReason(reason)
	}
	if metadata != nil {
		v.Metadata = assistantwire.HealthArchiveMetadata(*metadata)
	}
	if extra != nil {
		v.Extra = assistantwire.HealthArchiveExtra(*extra)
	}
	if associations != nil {
		if err := json.Unmarshal([]byte(*associations), &v.Associations); err != nil {
			return v, err
		}
	}
	return v, nil
}

func scanHealthArchiveRows(rows pgx.Rows) ([]assistantwire.HealthArchiveSample, error) {
	defer rows.Close()
	out := []assistantwire.HealthArchiveSample{}
	for rows.Next() {
		v, err := scanHealthArchive(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func healthArchiveChanges(ctx context.Context, q rowQuerier, high int64, after assistantwire.HealthArchiveSeq,
	limit int, types []assistantwire.HealthArchiveSampleType) (assistantwire.HealthArchiveChanges, error) {
	out := assistantwire.HealthArchiveChanges{Changes: []assistantwire.HealthArchiveSample{}}
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = string(t)
	}
	rows, err := q.Query(ctx, `SELECT `+healthArchiveColumns+` WHERE s.seq > $1 AND s.seq <= $2
		AND (cardinality($3::text[]) = 0 OR s.type = ANY($3::text[])) ORDER BY s.seq LIMIT $4`, int64(after), high, names, limit+1)
	if err != nil {
		return out, err
	}
	page, err := scanHealthArchiveRows(rows)
	if err != nil {
		return out, err
	}
	next := max(int64(after), high)
	if len(page) > limit {
		page, out.HasMore = page[:limit], true
		next = int64(page[limit-1].Seq)
	}
	out.Changes, out.Next, out.HighWater = page, strconv.FormatInt(next, 10), strconv.FormatInt(high, 10)
	return out, nil
}
