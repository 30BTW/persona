package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/activity"
	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

const (
	offlineCacheCollection    = "state"
	offlineCacheSettingsKey   = "offline_cache/settings"
	offlineCacheSummaryPrefix = "offline_cache/summary/"
	offlineCacheSummaryUpper  = "offline_cache/summary0"
	offlineCacheAttempts      = 8
)

var (
	errOfflineCacheRevision = errors.New("health offline cache: revision conflict")
	errOfflineCacheDisabled = errors.New("health offline cache: disabled")
	errOfflineCacheCAS      = errors.New("health offline cache: record conflict")
)

type offlineCacheSettings struct {
	Enabled  bool  `json:"enabled"`
	Revision int64 `json:"revision"`
}

type offlineCacheDeviceMeta struct {
	CredentialID string    `json:"credential_id"`
	DeviceName   string    `json:"device_name"`
	AsOf         time.Time `json:"as_of"`
	ExpiresAt    time.Time `json:"expires_at"`
	MetricsCount int       `json:"metrics_count"`
	PayloadBytes int       `json:"payload_bytes"`
}

type offlineCacheSummary struct {
	CredentialID  string          `json:"credential_id"`
	DeviceName    string          `json:"device_name"`
	ClientHint    string          `json:"client_hint"`
	AsOf          time.Time       `json:"as_of"`
	ExpiresAt     time.Time       `json:"expires_at"`
	TimeZone      string          `json:"time_zone"`
	WindowDays    int             `json:"window_days"`
	Metrics       []string        `json:"metrics"`
	RowsJSON      json.RawMessage `json:"rows_json"`
	PayloadBytes  int             `json:"payload_bytes"`
	ContentSHA256 []byte          `json:"content_sha256"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// The Manager scopes records to the Health installation. The reserved keys
// and sort range keep offline cache operations away from other state records.
type offlineCacheStore struct{ hub *ext.Hub }

func (s *offlineCacheStore) activitySummary(ctx context.Context, selectedID string, now time.Time) (activity.CachedSummary, error) {
	if s == nil || !validOfflineCacheDeviceID(selectedID) {
		return activity.CachedSummary{}, nil
	}
	// The relay routes paired phones by their authenticated credential ID,
	// which is also the key the Manager stamped on the cache upload.
	key := offlineCacheSummaryPrefix + selectedID
	rows, err := recordio.GetMany(ctx, s.hub, offlineCacheCollection, []string{offlineCacheSettingsKey, key})
	if err != nil {
		return activity.CachedSummary{}, err
	}
	setting, err := decodeOfflineCacheSettings(rows[offlineCacheSettingsKey])
	if err != nil || !setting.Enabled {
		return activity.CachedSummary{}, err
	}
	row, found := rows[key]
	if !found {
		return activity.CachedSummary{}, nil
	}
	var summary offlineCacheSummary
	if err := json.Unmarshal(row.Data, &summary); err != nil {
		return activity.CachedSummary{}, err
	}
	if summary.CredentialID != selectedID || summary.AsOf.IsZero() ||
		summary.WindowDays < 1 || summary.WindowDays > offlineCacheMaxDays ||
		summary.AsOf.After(now.Add(5*time.Minute)) || !summary.AsOf.Add(offlineCacheTTL).After(now) ||
		!summary.ExpiresAt.After(now) {
		return activity.CachedSummary{}, nil
	}
	return activity.CachedSummary{
		AsOf: summary.AsOf, TimeZone: summary.TimeZone, WindowDays: summary.WindowDays, Rows: summary.RowsJSON,
	}, nil
}

func decodeOfflineCacheSettings(row recordio.Record) (offlineCacheSettings, error) {
	var settings offlineCacheSettings
	if row.Seq == 0 {
		return settings, nil
	}
	err := json.Unmarshal(row.Data, &settings)
	return settings, err
}

func (s *offlineCacheStore) scanSummaries(ctx context.Context) ([]recordio.Record, int64, error) {
	// The exclusive bound replaces the last '/' with its byte successor.
	rows, high, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{
		Collection: offlineCacheCollection, Order: "sort_asc",
		LowerB64: base64.StdEncoding.EncodeToString([]byte(offlineCacheSummaryPrefix)),
		UpperB64: base64.StdEncoding.EncodeToString([]byte(offlineCacheSummaryUpper)),
	})
	if err != nil {
		return nil, 0, err
	}
	for _, row := range rows {
		if !strings.HasPrefix(row.Key, offlineCacheSummaryPrefix) {
			return nil, 0, ext.ErrRecordInvalid
		}
	}
	return rows, high, nil
}

func (s *offlineCacheStore) status(ctx context.Context, now time.Time) (offlineCacheSettings, []offlineCacheDeviceMeta, error) {
	devices := []offlineCacheDeviceMeta{}
	row, _, err := recordio.Get(ctx, s.hub, offlineCacheCollection, offlineCacheSettingsKey)
	if err != nil {
		return offlineCacheSettings{}, nil, err
	}
	settings, err := decodeOfflineCacheSettings(row)
	if err != nil || !settings.Enabled {
		return settings, devices, err
	}
	rows, _, err := s.scanSummaries(ctx)
	if err != nil {
		return settings, nil, err
	}
	for _, row := range rows {
		var summary struct {
			offlineCacheDeviceMeta
			Metrics []string `json:"metrics"`
		}
		if err := json.Unmarshal(row.Data, &summary); err != nil {
			return settings, nil, err
		}
		if summary.ExpiresAt.After(now) {
			summary.MetricsCount = len(summary.Metrics)
			devices = append(devices, summary.offlineCacheDeviceMeta)
		}
	}
	slices.SortFunc(devices, func(a, b offlineCacheDeviceMeta) int {
		if order := b.AsOf.Compare(a.AsOf); order != 0 {
			return order
		}
		return cmp.Compare(a.CredentialID, b.CredentialID)
	})
	return settings, devices, nil
}

func (s *offlineCacheStore) setEnabled(ctx context.Context, enabled bool, revision int64) (offlineCacheSettings, int64, error) {
	for range offlineCacheAttempts {
		row, _, err := recordio.Get(ctx, s.hub, offlineCacheCollection, offlineCacheSettingsKey)
		if err != nil {
			return offlineCacheSettings{}, 0, err
		}
		current, err := decodeOfflineCacheSettings(row)
		if err != nil {
			return offlineCacheSettings{}, 0, err
		}
		if revision != current.Revision {
			return current, 0, errOfflineCacheRevision
		}
		if enabled == current.Enabled {
			return current, 0, nil
		}
		next := offlineCacheSettings{Enabled: enabled, Revision: revision + 1}
		put, err := recordio.PutJSON(offlineCacheCollection, offlineCacheSettingsKey, row.Seq, []byte(offlineCacheSettingsKey), next)
		if err != nil {
			return current, 0, err
		}
		ops := []wire.RecordOperation{put}
		var guards []wire.RecordGuard
		if !enabled {
			rows, high, err := s.scanSummaries(ctx)
			if err != nil {
				return current, 0, err
			}
			for _, row := range rows {
				ops = append(ops, recordio.Remove(offlineCacheCollection, row.Key, row.Seq))
			}
			// An upload may insert a key absent from the scan. Pin the
			// collection high-water mark so the purge also observes that key.
			guards = []wire.RecordGuard{offlineCacheGuard(high)}
		}
		err = recordio.Commit(ctx, s.hub, ops, guards...)
		if recordio.IsConflict(err) {
			continue
		}
		return next, int64(len(ops) - 1), err
	}
	return offlineCacheSettings{}, 0, errOfflineCacheCAS
}

func (s *offlineCacheStore) putSummary(ctx context.Context, next offlineCacheSummary) (bool, error) {
	key := offlineCacheSummaryPrefix + next.CredentialID
	for range offlineCacheAttempts {
		rows, err := recordio.GetMany(ctx, s.hub, offlineCacheCollection, []string{offlineCacheSettingsKey, key})
		if err != nil {
			return false, err
		}
		settingRow := rows[offlineCacheSettingsKey]
		settings, err := decodeOfflineCacheSettings(settingRow)
		if err != nil {
			return false, err
		}
		if !settings.Enabled {
			return false, errOfflineCacheDisabled
		}
		row := rows[key]
		stored := next
		var unchanged bool
		if row.Seq != 0 {
			var old offlineCacheSummary
			if err := json.Unmarshal(row.Data, &old); err != nil {
				return false, err
			}
			if next.AsOf.Before(old.AsOf) {
				return true, nil
			}
			unchanged = bytes.Equal(old.ContentSHA256, next.ContentSHA256)
			if unchanged {
				if next.AsOf.Equal(old.AsOf) {
					return true, nil
				}
				stored = old
				stored.AsOf, stored.ExpiresAt, stored.UpdatedAt = next.AsOf, next.ExpiresAt, next.UpdatedAt
				stored.DeviceName, stored.ClientHint = next.DeviceName, next.ClientHint
			}
		}
		put, err := recordio.PutJSON(offlineCacheCollection, key, row.Seq, []byte(key), stored)
		if err != nil {
			return false, err
		}
		err = recordio.Commit(ctx, s.hub, []wire.RecordOperation{
			recordio.Check(offlineCacheCollection, offlineCacheSettingsKey, settingRow.Seq), put,
		})
		if recordio.IsConflict(err) {
			continue
		}
		return unchanged, err
	}
	return false, errOfflineCacheCAS
}

func offlineCacheGuard(high int64) wire.RecordGuard {
	return wire.RecordGuard{Collection: offlineCacheCollection, ExpectedHighSeq: ext.RecordSequence(high)}
}

func (s *offlineCacheStore) deleteSummaries(ctx context.Context, credential string) (int64, error) {
	for range offlineCacheAttempts {
		var ops []wire.RecordOperation
		var guards []wire.RecordGuard
		if credential != "" {
			key := offlineCacheSummaryPrefix + credential
			row, found, err := recordio.Get(ctx, s.hub, offlineCacheCollection, key)
			if err != nil || !found {
				return 0, err
			}
			ops = []wire.RecordOperation{recordio.Remove(offlineCacheCollection, key, row.Seq)}
		} else {
			rows, high, err := s.scanSummaries(ctx)
			if err != nil {
				return 0, err
			}
			for _, row := range rows {
				ops = append(ops, recordio.Remove(offlineCacheCollection, row.Key, row.Seq))
			}
			guards = []wire.RecordGuard{offlineCacheGuard(high)}
		}
		err := recordio.Commit(ctx, s.hub, ops, guards...)
		if recordio.IsConflict(err) {
			continue
		}
		return int64(len(ops)), err
	}
	return 0, errOfflineCacheCAS
}

func (s *offlineCacheStore) prune(ctx context.Context, now time.Time) error {
	rows, _, err := s.scanSummaries(ctx)
	if err != nil {
		return err
	}
	var ops []wire.RecordOperation
	for _, row := range rows {
		var meta offlineCacheDeviceMeta
		if err := json.Unmarshal(row.Data, &meta); err != nil {
			return err
		}
		if !meta.ExpiresAt.After(now) {
			ops = append(ops, recordio.Remove(offlineCacheCollection, row.Key, row.Seq))
		}
	}
	// Each remove compares its revision so pruning cannot delete a refreshed snapshot.
	return recordio.Commit(ctx, s.hub, ops)
}

// Prune on start and then hourly, like the legacy cache. Reads exclude
// expired rows even when the next sweep has yet to remove them.
func (svc *service) runOfflineCachePrune(ctx context.Context, stop <-chan struct{}, store *offlineCacheStore) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-timer.C:
		}
		if stopRequested(stop) || ctx.Err() != nil {
			return
		}
		sweepCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_ = store.prune(sweepCtx, svc.clock.Now())
		cancel()
		timer.Reset(time.Hour)
	}
}
