package devices

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

// RecordStore persists tells, their private client-idempotency index, workout
// receipts and large raw-report chunks in exact-grant collections. The host
// owns installation partitioning; all identity fields below still come from
// the trusted caller binding and are persisted explicitly.
type RecordStore struct {
	hub       *ext.Hub
	historyMu sync.Mutex
	history   recordio.Timeline[WorkoutInterval]
}

// NewRecordStore constructs the production Devices store. Callers should only
// use it after checking storage_records and the device collection grants.
func NewRecordStore(hub *ext.Hub) *RecordStore { return &RecordStore{hub: hub} }

var (
	_ TellStore            = (*RecordStore)(nil)
	_ WorkoutStore         = (*RecordStore)(nil)
	_ DeviceSelectionStore = (*RecordStore)(nil)
)

const (
	recordCollectionTells        = "devices_tells"
	recordCollectionClients      = "devices_clients"
	recordCollectionWorkouts     = "devices_workouts"
	recordCollectionWorkoutParts = "devices_workout_parts"

	// Keep each raw chunk comfortably below the 96 KiB record cap, including
	// the host's record metadata and base64 RPC expansion.
	workoutRawChunkBytes = 48 << 10

	// workoutRawMaxBytes is the largest split report the store reads back, so nothing may split a larger one.
	workoutRawMaxBytes = 1 << 20

	// tellOrderKey shares the tell collection but is never returned as an inbox
	// row. Its compare-and-set allocates the stable oldest-first order.
	tellOrderKey = "__tell_order__"

	// selectedDeviceKey lives in the already-granted client-index collection.
	// Tell index keys always have the tell_ prefix, so this reserved key cannot
	// collide with a real idempotency entry.
	selectedDeviceKey = "__selected_device__"

	recordCreateAttempts = 12
)

type tellDTO struct {
	ID                string       `json:"id"`
	InstallationID    string       `json:"installation_id"`
	ClientID          string       `json:"client_id"`
	DeviceID          string       `json:"device_id"`
	Text              string       `json:"text"`
	Source            CallerSource `json:"source"`
	State             TellState    `json:"state"`
	ReceivedAt        time.Time    `json:"received_at"`
	DeliveredAt       time.Time    `json:"delivered_at,omitempty"`
	ExecutedAt        time.Time    `json:"executed_at,omitempty"`
	Attempts          int          `json:"attempts"`
	LastAttemptAt     time.Time    `json:"last_attempt_at,omitempty,omitzero"`
	LastFailure       string       `json:"last_failure,omitempty"`
	DeliveryID        string       `json:"delivery_id,omitempty"`
	ExecutionID       string       `json:"execution_id,omitempty"`
	Order             int64        `json:"order"`
	ReconcileRequired bool         `json:"reconcile_required,omitempty"`
	HostReceipt       bool         `json:"host_receipt,omitempty"`
}

type tellClientDTO struct {
	TellID string `json:"tell_id"`
}

type selectedDeviceDTO struct {
	DeviceID string `json:"device_id"`
}

type tellOrderDTO struct {
	Next int64 `json:"next"`
}

type workoutRawParts struct {
	Digest   string   `json:"digest"`
	Size     int      `json:"size"`
	PartKeys []string `json:"part_keys"`
}

type workoutReceiptDTO struct {
	Key         string           `json:"key"`
	WorkoutID   string           `json:"workout_id"`
	TaskID      string           `json:"task_id"`
	TrainingDay TrainingDay      `json:"training_day"`
	AcceptedAt  time.Time        `json:"accepted_at"`
	CompatRaw   json.RawMessage  `json:"compat_raw,omitempty"`
	RawParts    *workoutRawParts `json:"compat_raw_parts,omitempty"`
}

func tellToDTO(tell Tell, order int64) tellDTO {
	return tellDTO{
		ID: tell.ID, InstallationID: tell.InstallationID, ClientID: tell.ClientID,
		DeviceID: tell.DeviceID, Text: tell.Text, Source: tell.Source, State: tell.State,
		ReceivedAt: tell.ReceivedAt, DeliveredAt: tell.DeliveredAt, ExecutedAt: tell.ExecutedAt,
		Attempts: tell.Attempts, LastAttemptAt: tell.LastAttemptAt, LastFailure: tell.LastFailure,
		DeliveryID: tell.DeliveryID, ExecutionID: tell.ExecutionID, Order: order, ReconcileRequired: tell.ReconcileRequired,
		HostReceipt: tell.HostReceipt,
	}
}

func (d tellDTO) tell() Tell {
	return Tell{
		ID: d.ID, InstallationID: d.InstallationID, ClientID: d.ClientID, DeviceID: d.DeviceID,
		Text: d.Text, Source: d.Source, State: d.State, ReceivedAt: d.ReceivedAt,
		DeliveredAt: d.DeliveredAt, ExecutedAt: d.ExecutedAt, Attempts: d.Attempts,
		LastAttemptAt: d.LastAttemptAt, LastFailure: d.LastFailure, DeliveryID: d.DeliveryID,
		ExecutionID: d.ExecutionID, ReconcileRequired: d.ReconcileRequired, HostReceipt: d.HostReceipt,
	}
}

func tellSortKey(order int64, id string) []byte {
	key := make([]byte, 8, 8+len(id))
	binary.BigEndian.PutUint64(key, uint64(order))
	return append(key, id...)
}

func (s *RecordStore) available() error {
	if s == nil || s.hub == nil {
		return ErrUnavailable
	}
	return nil
}

// LoadSelectedDevice reads the reserved selection row from devices_clients.
// A missing row means that no explicit selection has been saved.
func (s *RecordStore) LoadSelectedDevice(ctx context.Context) (string, error) {
	if err := s.available(); err != nil {
		return "", err
	}
	record, found, err := recordio.Get(ctx, s.hub, recordCollectionClients, selectedDeviceKey)
	if err != nil || !found {
		return "", err
	}
	var dto selectedDeviceDTO
	if err := json.Unmarshal(record.Data, &dto); err != nil {
		return "", err
	}
	deviceID := strings.TrimSpace(dto.DeviceID)
	if deviceID != "" && !validRoutingValue(deviceID, 128) {
		return "", ErrInvalidQuery
	}
	return deviceID, nil
}

// SaveSelectedDevice compares and swaps the single selection row. Concurrent
// owner actions retry against the latest revision; a failed commit does not
// change the caller's in-memory routing selection.
func (s *RecordStore) SaveSelectedDevice(ctx context.Context, deviceID string) error {
	if err := s.available(); err != nil {
		return err
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID != "" && !validRoutingValue(deviceID, 128) {
		return ErrInvalidQuery
	}
	for attempt := 0; attempt < recordCreateAttempts; attempt++ {
		record, found, err := recordio.Get(ctx, s.hub, recordCollectionClients, selectedDeviceKey)
		if err != nil {
			return err
		}
		expected := int64(0)
		if found {
			expected = record.Seq
		}
		op, err := recordio.PutJSON(recordCollectionClients, selectedDeviceKey, expected,
			[]byte(selectedDeviceKey), selectedDeviceDTO{DeviceID: deviceID})
		if err != nil {
			return err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return err
		}
		return nil
	}
	return ErrConflict
}

func (s *RecordStore) CreateTell(ctx context.Context, tell Tell) (Tell, bool, error) {
	if err := s.available(); err != nil {
		return Tell{}, false, err
	}
	clientKey := tellIdempotencyKey(tell.InstallationID, tell.ClientID)
	for attempt := 0; attempt < recordCreateAttempts; attempt++ {
		if existing, found, err := s.tellByClientKey(ctx, clientKey); err != nil {
			return Tell{}, false, err
		} else if found {
			if err := checkTellReplay(existing, tell); err != nil {
				return Tell{}, false, err
			}
			return existing, false, nil
		}

		_, tellExists, err := recordio.Get(ctx, s.hub, recordCollectionTells, tell.ID)
		if err != nil {
			return Tell{}, false, err
		}
		if tellExists {
			// A concurrent identical creator can commit the tell and its
			// client index between our two point reads. Re-read the index
			// before treating the pre-existing tell as a conflict; without
			// this reconciliation a loser fails instead of replaying the
			// winner.
			if existing, found, readErr := s.tellByClientKey(ctx, clientKey); readErr != nil {
				return Tell{}, false, readErr
			} else if found {
				if err := checkTellReplay(existing, tell); err != nil {
					return Tell{}, false, err
				}
				return existing, false, nil
			}
			return Tell{}, false, ErrConflict
		}
		orderRecord, orderExists, err := recordio.Get(ctx, s.hub, recordCollectionTells, tellOrderKey)
		if err != nil {
			return Tell{}, false, err
		}
		var order tellOrderDTO
		if orderExists {
			if err := json.Unmarshal(orderRecord.Data, &order); err != nil {
				return Tell{}, false, err
			}
		}
		order.Next++
		expectedOrder := int64(0)
		if orderExists {
			expectedOrder = orderRecord.Seq
		}

		tell.State = TellReceived
		data, err := json.Marshal(tellToDTO(tell, order.Next))
		if err != nil {
			return Tell{}, false, err
		}
		tellOp, err := ext.RecordPut(recordCollectionTells, tell.ID, 0, tellSortKey(order.Next, tell.ID), data)
		if err != nil {
			return Tell{}, false, err
		}
		clientOp, err := recordio.PutJSON(recordCollectionClients, clientKey, 0, []byte(clientKey), tellClientDTO{TellID: tell.ID})
		if err != nil {
			return Tell{}, false, err
		}
		orderOp, err := recordio.PutJSON(recordCollectionTells, tellOrderKey, expectedOrder, []byte(tellOrderKey), order)
		if err != nil {
			return Tell{}, false, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{tellOp, clientOp, orderOp}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			// A lost response may already have committed this exact tell.
			if existing, found, readErr := s.tellByClientKey(ctx, clientKey); readErr == nil && found {
				if err := checkTellReplay(existing, tell); err != nil {
					return Tell{}, false, err
				}
				return existing, false, nil
			}
			return Tell{}, false, err
		}
		return tell, true, nil
	}
	// Under sustained contention the CAS loop can exhaust its attempts even
	// though the winner committed the client index. Reconcile once before
	// surfacing a conflict; a genuinely different payload still conflicts.
	if existing, found, readErr := s.tellByClientKey(ctx, clientKey); readErr != nil {
		return Tell{}, false, readErr
	} else if found {
		if err := checkTellReplay(existing, tell); err != nil {
			return Tell{}, false, err
		}
		return existing, false, nil
	}
	return Tell{}, false, ErrConflict
}

func (s *RecordStore) GetTell(ctx context.Context, id string) (Tell, bool, error) {
	if err := s.available(); err != nil {
		return Tell{}, false, err
	}
	if id == tellOrderKey {
		return Tell{}, false, nil
	}
	record, found, err := recordio.Get(ctx, s.hub, recordCollectionTells, id)
	if err != nil || !found {
		return Tell{}, false, err
	}
	var dto tellDTO
	if err := json.Unmarshal(record.Data, &dto); err != nil {
		return Tell{}, false, err
	}
	return dto.tell(), true, nil
}

func (s *RecordStore) GetTellByClient(ctx context.Context, installationID, clientID string) (Tell, bool, error) {
	if err := s.available(); err != nil {
		return Tell{}, false, err
	}
	return s.tellByClientKey(ctx, tellIdempotencyKey(installationID, clientID))
}

func (s *RecordStore) tellByClientKey(ctx context.Context, clientKey string) (Tell, bool, error) {
	record, found, err := recordio.Get(ctx, s.hub, recordCollectionClients, clientKey)
	if err != nil || !found {
		return Tell{}, false, err
	}
	var index tellClientDTO
	if err := json.Unmarshal(record.Data, &index); err != nil {
		return Tell{}, false, err
	}
	return s.GetTell(ctx, index.TellID)
}

func (s *RecordStore) allTells(ctx context.Context) ([]tellDTO, error) {
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{
		Collection: recordCollectionTells, Order: "sort_asc", Limit: ext.RecordScanLimit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]tellDTO, 0, len(records))
	for _, record := range records {
		if record.Key == tellOrderKey {
			continue
		}
		var dto tellDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *RecordStore) ListTells(ctx context.Context, q TellQuery) (TellPage, error) {
	if err := s.available(); err != nil {
		return TellPage{}, err
	}
	limit := clampPageSize(q.Limit)
	tells, err := s.allTells(ctx)
	if err != nil {
		return TellPage{}, err
	}
	total := len(tells)
	start, end, next, hasMore, err := pageBounds(total, limit, q.Cursor)
	if err != nil {
		return TellPage{}, err
	}
	items := make([]Tell, 0, end-start)
	for _, dto := range tells[start:end] {
		items = append(items, dto.tell())
	}
	return TellPage{Items: items, NextCursor: next, HasMore: hasMore}, nil
}

func (s *RecordStore) TellCounts(ctx context.Context) (TellCounts, error) {
	if err := s.available(); err != nil {
		return TellCounts{}, err
	}
	tells, err := s.allTells(ctx)
	if err != nil {
		return TellCounts{}, err
	}
	var counts TellCounts
	for _, dto := range tells {
		switch dto.State {
		case TellReceived:
			counts.Received++
		case TellDelivered:
			counts.Delivered++
		case TellExecuted:
			counts.Executed++
		case TellFailed:
			counts.Failed++
		}
	}
	return counts, nil
}

// LegacyFailed returns the preserved terminal failure reason for a migrated
// tell. Ordinary lifecycle transitions never move a failed row.
func (t Tell) LegacyFailed() (reason string, ok bool) {
	if t.State != TellFailed {
		return "", false
	}
	return t.LastFailure, true
}

// updateTell performs one compare-and-set transition. mutate returns false
// when the current row already represents the requested idempotent outcome.
func (s *RecordStore) updateTell(ctx context.Context, id string, mutate func(*Tell) (bool, error)) (Tell, bool, error) {
	if err := s.available(); err != nil {
		return Tell{}, false, err
	}
	for attempt := 0; attempt < recordCreateAttempts; attempt++ {
		record, found, err := recordio.Get(ctx, s.hub, recordCollectionTells, id)
		if err != nil {
			return Tell{}, false, err
		}
		if !found || id == tellOrderKey {
			return Tell{}, false, ErrNotFound
		}
		var dto tellDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return Tell{}, false, err
		}
		tell := dto.tell()
		changed, err := mutate(&tell)
		if err != nil {
			return Tell{}, false, err
		}
		if !changed {
			return tell, false, nil
		}
		next := tellToDTO(tell, dto.Order)
		data, err := json.Marshal(next)
		if err != nil {
			return Tell{}, false, err
		}
		op, err := ext.RecordPut(recordCollectionTells, id, record.Seq, record.SortKey, data)
		if err != nil {
			return Tell{}, false, err
		}
		if err := recordio.Commit(ctx, s.hub, []wire.RecordOperation{op}); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			return Tell{}, false, err
		}
		return tell, true, nil
	}
	return Tell{}, false, ErrConflict
}

func (s *RecordStore) MarkTellDelivered(ctx context.Context, id, deliveryID string, at time.Time) (Tell, bool, error) {
	return s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		switch tell.State {
		case TellExecuted, TellDelivered:
			return false, nil
		case TellReceived:
			tell.State = TellDelivered
			tell.DeliveredAt = at
			tell.DeliveryID = deliveryID
			tell.LastFailure = ""
			tell.ReconcileRequired = false
			return true, nil
		default:
			return false, ErrInvalidTransition
		}
	})
}

func (s *RecordStore) MarkTellExecuted(ctx context.Context, id, executionID string, at time.Time) (Tell, bool, error) {
	return s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		switch tell.State {
		case TellExecuted:
			return false, nil
		case TellDelivered:
			tell.State = TellExecuted
			tell.ExecutedAt = at
			tell.ExecutionID = executionID
			return true, nil
		case TellReceived:
			return false, ErrInvalidTransition
		default:
			return false, ErrInvalidTransition
		}
	})
}

func (s *RecordStore) RecordTellAttempt(ctx context.Context, id, failure string, at time.Time) (Tell, error) {
	tell, _, err := s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		if tell.State != TellReceived {
			return false, nil
		}
		tell.Attempts++
		tell.LastAttemptAt = at
		tell.LastFailure = failure
		return true, nil
	})
	return tell, err
}

// ReserveTellDelivery marks a received row in doubt on the revision it read.
func (s *RecordStore) ReserveTellDelivery(ctx context.Context, id string) (Tell, bool, error) {
	reserved := false
	tell, _, err := s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		reserved = tell.reserve()
		return reserved, nil
	})
	return tell, reserved && err == nil, err
}

// ReleaseTellDelivery frees a reserved row the host proved it never sent.
func (s *RecordStore) ReleaseTellDelivery(ctx context.Context, id string) (Tell, error) {
	tell, _, err := s.updateTell(ctx, id, func(tell *Tell) (bool, error) { return tell.release(), nil })
	return tell, err
}

// MarkTellFailed terminally preserves an exhausted or expired received tell.
func (s *RecordStore) MarkTellFailed(ctx context.Context, id, reason string, _ time.Time) (Tell, error) {
	tell, _, err := s.updateTell(ctx, id, func(tell *Tell) (bool, error) {
		switch tell.State {
		case TellFailed:
			return false, nil
		case TellReceived:
			tell.State = TellFailed
			tell.LastFailure = reason
			return true, nil
		default:
			return false, ErrInvalidTransition
		}
	})
	return tell, err
}

func (s *RecordStore) GetWorkoutReceipt(ctx context.Context, key string) (WorkoutReceipt, bool, error) {
	if err := s.available(); err != nil {
		return WorkoutReceipt{}, false, err
	}
	record, found, err := recordio.Get(ctx, s.hub, recordCollectionWorkouts, key)
	if err != nil || !found {
		return WorkoutReceipt{}, false, err
	}
	receipt, err := s.decodeReceipt(ctx, record)
	return receipt, err == nil, err
}

func (s *RecordStore) decodeReceipt(ctx context.Context, record recordio.Record) (WorkoutReceipt, error) {
	var dto legacyWorkoutReceiptDTO
	if err := json.Unmarshal(record.Data, &dto); err != nil {
		return WorkoutReceipt{}, err
	}
	if err := s.hydrateWorkoutRaw(ctx, &dto.workoutReceiptDTO); err != nil {
		return WorkoutReceipt{}, err
	}
	if len(dto.CompatRaw) == 0 {
		dto.CompatRaw = dto.LegacyReport
	}
	return workoutReceiptFromDTO(dto.workoutReceiptDTO), nil
}

func (s *RecordStore) SaveWorkoutReceipt(ctx context.Context, receipt WorkoutReceipt) (WorkoutReceipt, bool, error) {
	if err := s.available(); err != nil {
		return WorkoutReceipt{}, false, err
	}
	if receipt.Key == "" {
		return WorkoutReceipt{}, false, ErrInvalidQuery
	}
	for attempt := 0; attempt < recordCreateAttempts; attempt++ {
		if existing, found, err := s.GetWorkoutReceipt(ctx, receipt.Key); err != nil {
			return WorkoutReceipt{}, false, err
		} else if found {
			return existing, false, nil
		}
		dto := workoutReceiptToDTO(receipt)
		ops, err := s.workoutReceiptOperations(ctx, &dto)
		if err != nil {
			return WorkoutReceipt{}, false, err
		}
		if err := recordio.Commit(ctx, s.hub, ops); err != nil {
			if recordio.IsConflict(err) {
				continue
			}
			// A lost response may already have committed this exact receipt.
			if existing, found, readErr := s.GetWorkoutReceipt(ctx, receipt.Key); readErr == nil && found {
				return existing, false, nil
			}
			return WorkoutReceipt{}, false, err
		}
		return receipt, true, nil
	}
	return WorkoutReceipt{}, false, ErrUnavailable
}

func (s *RecordStore) workoutReceiptOperations(ctx context.Context, dto *workoutReceiptDTO) ([]wire.RecordOperation, error) {
	var chunkOps []wire.RecordOperation
	if len(dto.CompatRaw) > workoutRawChunkBytes {
		parts, chunks := splitWorkoutRaw(dto.CompatRaw)
		dto.CompatRaw = nil
		dto.RawParts = parts

		existing, err := recordio.GetMany(ctx, s.hub, recordCollectionWorkoutParts, parts.PartKeys)
		if err != nil {
			return nil, err
		}
		for _, key := range parts.PartKeys {
			if prior, ok := existing[key]; ok {
				if string(prior.Data) != string(chunks[key]) {
					return nil, ext.ErrRecordInvalid
				}
				continue
			}
			op, err := ext.RecordPut(recordCollectionWorkoutParts, key, 0, []byte(key), chunks[key])
			if err != nil {
				return nil, err
			}
			chunkOps = append(chunkOps, op)
		}
	}

	data, err := json.Marshal(dto)
	if err != nil {
		return nil, err
	}
	if len(data) > ext.RecordValueBytes {
		return nil, ext.ErrRecordInvalid
	}
	receiptOp, err := ext.RecordPut(recordCollectionWorkouts, dto.Key, 0, []byte(dto.Key), data)
	if err != nil {
		return nil, err
	}
	return append([]wire.RecordOperation{receiptOp}, chunkOps...), nil
}

// splitWorkoutRaw cuts a report into content-addressed parts, which hydrateWorkoutRaw puts together and checks.
func splitWorkoutRaw(raw []byte) (*workoutRawParts, map[string][]byte) {
	digest := sha256.Sum256(raw)
	parts := &workoutRawParts{Digest: hex.EncodeToString(digest[:]), Size: len(raw)}
	chunks := make(map[string][]byte)
	for start, index := 0, 0; start < len(raw); start, index = start+workoutRawChunkBytes, index+1 {
		key := workoutRawPartKey(parts.Digest, index)
		parts.PartKeys = append(parts.PartKeys, key)
		chunks[key] = raw[start:min(start+workoutRawChunkBytes, len(raw))]
	}
	return parts, chunks
}

func workoutRawPartKey(digest string, index int) string {
	return "raw_" + digest + "_" + strconv.Itoa(index)
}

func (s *RecordStore) hydrateWorkoutRaw(ctx context.Context, dto *workoutReceiptDTO) error {
	parts := dto.RawParts
	if parts == nil {
		return nil
	}
	expectedParts := (parts.Size + workoutRawChunkBytes - 1) / workoutRawChunkBytes
	if parts.Size <= 0 || parts.Size > workoutRawMaxBytes || len(parts.PartKeys) != expectedParts {
		return ext.ErrRecordInvalid
	}
	records, err := recordio.GetMany(ctx, s.hub, recordCollectionWorkoutParts, parts.PartKeys)
	if err != nil {
		return err
	}
	raw := make([]byte, 0, parts.Size)
	for _, key := range parts.PartKeys {
		record, ok := records[key]
		if !ok {
			return ext.ErrRecordInvalid
		}
		raw = append(raw, record.Data...)
	}
	if len(raw) != parts.Size {
		return ext.ErrRecordInvalid
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != parts.Digest || !json.Valid(raw) {
		return ext.ErrRecordInvalid
	}
	dto.CompatRaw = append(json.RawMessage(nil), raw...)
	return nil
}

func (s *RecordStore) ListWorkoutReceipts(ctx context.Context, q WorkoutReceiptQuery) (WorkoutReceiptPage, error) {
	if err := s.available(); err != nil {
		return WorkoutReceiptPage{}, err
	}
	limit := clampPageSize(q.Limit)
	records, _, err := recordio.Scan(ctx, s.hub, wire.RecordsScanParams{
		Collection: recordCollectionWorkouts, Order: "seq_asc", Limit: ext.RecordScanLimit,
	})
	if err != nil {
		return WorkoutReceiptPage{}, err
	}
	receipts := make([]WorkoutReceipt, 0, len(records))
	for _, record := range records {
		var dto workoutReceiptDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return WorkoutReceiptPage{}, err
		}
		receipts = append(receipts, workoutReceiptFromDTO(dto))
	}
	total := len(receipts)
	start, end, next, hasMore, err := pageBounds(total, limit, q.Cursor)
	if err != nil {
		return WorkoutReceiptPage{}, err
	}
	items := make([]WorkoutReceipt, 0, end-start)
	// Newest first, matching MemoryStore's reversed insertion order.
	for i := start; i < end; i++ {
		items = append(items, receipts[total-1-i])
	}
	return WorkoutReceiptPage{Items: items, NextCursor: next, HasMore: hasMore, Total: total}, nil
}

func workoutReceiptToDTO(receipt WorkoutReceipt) workoutReceiptDTO {
	return workoutReceiptDTO{
		Key: receipt.Key, WorkoutID: receipt.WorkoutID, TaskID: receipt.TaskID,
		TrainingDay: receipt.TrainingDay, AcceptedAt: receipt.AcceptedAt,
		CompatRaw: receipt.CompatRaw,
	}
}

func workoutReceiptFromDTO(dto workoutReceiptDTO) WorkoutReceipt {
	return WorkoutReceipt{
		Key: dto.Key, WorkoutID: dto.WorkoutID, TaskID: dto.TaskID,
		TrainingDay: dto.TrainingDay, AcceptedAt: dto.AcceptedAt,
		CompatRaw: dto.CompatRaw,
	}
}

// ReceiptWindow is for matching retained reports. Unlike the inbox it needs
// neither a total nor reverse order. Read just one host page and resume
// after its last sequence, even when record sizes shorten the page.
func (w *Workouts) ReceiptWindow(ctx context.Context, cursor string) (WorkoutReceiptPage, error) {
	const limit = 32
	s, ok := w.store.(*RecordStore)
	if !ok {
		return w.List(ctx, WorkoutReceiptQuery{Cursor: cursor, Limit: limit})
	}
	if err := s.available(); err != nil {
		return WorkoutReceiptPage{}, err
	}
	after := 0
	if cursor != "" {
		n, err := decodeCursor(cursor)
		if err != nil || n <= 0 {
			return WorkoutReceiptPage{}, ErrInvalidQuery
		}
		after = n
	}
	page, err := s.hub.RecordsScan(ctx, wire.RecordsScanParams{Collection: recordCollectionWorkouts, Order: "seq_asc", AfterSeq: strconv.Itoa(after), Limit: limit})
	if err != nil {
		return WorkoutReceiptPage{}, err
	}
	out := WorkoutReceiptPage{HasMore: page.HasMore}
	for _, raw := range page.Records {
		record, err := recordio.DecodeRecord(raw)
		if err != nil || record.Seq <= int64(after) {
			return WorkoutReceiptPage{}, ext.ErrRecordInvalid
		}
		var dto workoutReceiptDTO
		if err := json.Unmarshal(record.Data, &dto); err != nil {
			return WorkoutReceiptPage{}, err
		}
		out.Items = append(out.Items, workoutReceiptFromDTO(dto))
		after = int(record.Seq)
	}
	if out.HasMore {
		if len(out.Items) == 0 {
			return WorkoutReceiptPage{}, ext.ErrRecordInvalid
		}
		out.NextCursor = encodeCursor(after)
	}
	return out, nil
}
