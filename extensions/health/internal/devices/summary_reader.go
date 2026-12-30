package devices

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"
)

// SummaryReader binds a group of read-only windows to the selected phone.
// Each call still takes the normal relay authorization path on the phone.
type SummaryReader struct {
	owner  *Devices
	device Device
}

// SelectedSummaries checks the selected phone once for a set of summary reads.
// It does not probe any other phone to fill a missing selection.
func (d *Devices) SelectedSummaries(ctx context.Context) (*SummaryReader, error) {
	overview, err := d.overview(ctx, true)
	if err != nil {
		var unavailable *UnavailableError
		if errors.As(err, &unavailable) && unavailable.DeviceID == "" {
			return nil, &UnavailableError{DeviceID: overview.SelectedID, Availability: unavailable.Availability}
		}
		return nil, summaryReadError(err)
	}
	if !overview.Availability.Ready() {
		return nil, &UnavailableError{DeviceID: overview.SelectedID, Availability: overview.Availability}
	}
	for _, device := range overview.Devices {
		if device.ID == overview.SelectedID {
			return &SummaryReader{owner: d, device: device}, nil
		}
	}
	return nil, ErrUnavailable
}

func (r *SummaryReader) IsCurrent() bool { return r.owner.SelectedDevice() == r.device.ID }

func (r *SummaryReader) CanRead(kind DataType) bool {
	return len(r.device.Types) == 0 || slices.ContainsFunc(r.device.Types, func(support TypeSupport) bool {
		return support.Type == kind && support.Read
	})
}

// Read returns the values present in one window. Confirmed zeroes remain in
// the map. A result may contain confirmed values alongside a failed read.
func (r *SummaryReader) Read(ctx context.Context, from, until time.Time, kinds []DataType) (map[DataType]float64, error) {
	if !r.IsCurrent() {
		return nil, ErrDeviceMismatch
	}
	if len(kinds) == 0 {
		return nil, ErrInvalidQuery
	}
	query, err := normalizeQuery(Query{
		DeviceID: r.device.ID, Types: kinds, Start: from, End: until, Limit: len(kinds),
	}, r.owner.now())
	if err != nil {
		return nil, err
	}
	for _, kind := range kinds {
		if !r.CanRead(kind) {
			return nil, &UnavailableError{DeviceID: r.device.ID, Availability: AvailabilityPermissionRequired}
		}
	}
	page, err := r.owner.readSummaries(ctx, query)
	if err != nil {
		return nil, summaryReadError(err)
	}
	if page.HasMore {
		return nil, ErrUnavailable
	}
	values := make(map[DataType]float64, len(page.Items))
	for _, item := range page.Items {
		if !slices.Contains(kinds, item.Type) || math.IsNaN(item.Value) || math.IsInf(item.Value, 0) ||
			item.Value < 0 || (item.Unit != "" && item.Unit != item.Type.Unit()) {
			return nil, ErrUnavailable
		}
		if _, exists := values[item.Type]; exists {
			return nil, ErrUnavailable
		}
		values[item.Type] = item.Value
	}
	// Some sources return zero when a window contains no matching samples.
	// Use the same bounded record check as the Phone sync summary.
	var zeroes []DataType
	for _, kind := range kinds {
		value, present := values[kind]
		if present && value == 0 {
			delete(values, kind)
			zeroes = append(zeroes, kind)
		}
	}
	for _, kind := range zeroes {
		found, err := r.owner.summaryHasRecord(ctx, page, kind)
		if err != nil {
			return values, summaryReadError(relayReadError(r.device.ID, err))
		}
		if found {
			values[kind] = 0
		}
	}
	if !r.IsCurrent() {
		return nil, ErrDeviceMismatch
	}
	return values, nil
}

func summaryReadError(err error) error {
	if errors.Is(err, errRelayTimeout) {
		return context.DeadlineExceeded
	}
	return err
}
