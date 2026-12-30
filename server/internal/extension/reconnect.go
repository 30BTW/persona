package extension

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

var ErrStorageChoiceRequired = i18n.Err("extension-storage.choice_required")
var ErrStorageChoiceChanged = i18n.Err("extension-storage.restore_changed")

type reconnectStore interface {
	StorageRetentionStore
	ExtensionReconnect(context.Context, Record, json.RawMessage) (*extwire.StorageOffer, error)
}

// The manager owns the storage document format. Use its normal restore
// transformation for both an owner request and the installation transaction.
type reconnectPolicy struct {
	manager string
	initial json.RawMessage
	restore func(json.RawMessage) (json.RawMessage, any, bool, error)
}

func WithStorageReconnect(manager string, initial json.RawMessage, restore func(json.RawMessage) (json.RawMessage, any, bool, error)) RegistryOption {
	return func(r *Registry) { r.storage = reconnectPolicy{manager, initial, restore} }
}

// storageDecision travels only with the transaction, never the live registry.
type storageDecision struct {
	reconnectPolicy
	preview string
	request extwire.StorageRequestID
}

// A built-in handoff can replace a stop shell. Whether the store inserts
// or updates the installation row says nothing about its retained data.
func (pv *Preview) preparesReinstall() bool {
	return !pv.Upgrade || pv.builtinHandoff
}

func (r *Registry) offerReinstall(ctx context.Context, pv *Preview, cur *Extension) error {
	m := pv.Manifest
	store, ok := r.store.(reconnectStore)
	if !ok || m.Permissions.Storage == nil && m.Permissions.Secrets == nil {
		return nil
	}
	row := Record{ID: m.ID, Version: m.Version, Origin: pv.source.String(), MarketKey: pv.verifiedMarketKey, PackageDigest: pv.fingerprint, Granted: m.Permissions}
	// Never offer a different provider's data. The existing explicit purge
	// path still needs a preview when ordinary reinstall is incompatible.
	if err := store.PrepareExtensionReinstall(ctx, &row); err != nil {
		if errors.Is(err, ErrIdentity) {
			return nil
		}
		return err
	}
	// An enabled predecessor continues in place even before its first write.
	// A persisted stop shell needs a retirement and an unused target.
	predecessor := r.dormant[m.ID]
	if cur != nil {
		predecessor = cur.Record
	}
	if predecessor.Enabled || !predecessor.InstalledAt.IsZero() && row.ExpectedRetention.IsZero() {
		return nil
	}
	row.InstalledAt = predecessor.InstalledAt
	offer, err := store.ExtensionReconnect(ctx, row, r.storage.initial)
	if err != nil {
		return err
	}
	if offer != nil && offer.Occupied {
		return nil
	}
	pv.reviewStorage = true
	pv.offer = r.storage.bind(row, pv.ID, offer)
	return nil
}

// StorageOffer returns only what an owner can reconnect on an installed package.
func (r *Registry) StorageOffer(ctx context.Context, row Record) (*extwire.StorageOffer, error) {
	store, ok := r.store.(reconnectStore)
	if !ok || row.Source != SourceInstalled || row.Granted.Storage == nil && row.Granted.Secrets == nil {
		return nil, nil
	}
	offer, err := store.ExtensionReconnect(ctx, row, r.storage.initial)
	if err != nil {
		return nil, err
	}
	return r.storage.bind(row, "", offer), nil
}

// One deterministic request per choice. A changed generation (including the
// same space retired twice), installation, package or preview invalidates it.
func (policy reconnectPolicy) bind(row Record, preview string, offer *extwire.StorageOffer) *extwire.StorageOffer {
	if offer == nil || offer.Occupied {
		return offer
	}
	identity := row.InstalledAt.UnixMicro()
	if preview != "" {
		identity = row.ExpectedRetention.UnixMicro()
	}
	raw, _ := json.Marshal([]any{policy.manager, row.ID, row.StorageKey(), row.DataProvider(), row.Version, row.PackageDigest, preview, identity, offer.Items})
	id := func(source string) extwire.StorageRequestID {
		sum := sha256.Sum256(append(raw, source...))
		return extwire.StorageRequestID(hex.EncodeToString(sum[:]))
	}
	if preview != "" {
		offer.EmptyRequestID = id("")
	}
	for i := range offer.Items {
		offer.Items[i].RequestID = id(offer.Items[i].Source)
	}
	return offer
}

func (pv *Preview) NeedsStorageChoice() bool {
	if pv.offer != nil {
		return true
	}
	for _, p := range pv.Bundle {
		if p.offer != nil {
			return true
		}
	}
	return false
}

func (pv *Preview) checkChoices(consent PreviewRef) error {
	left := len(consent.StorageChoices)
	for _, p := range append([]*Preview{pv}, pv.Bundle...) {
		if p.offer == nil || p == pv && consent.DiscardRetained {
			continue
		}
		if consent.StorageChoices[p.ID] == "" {
			return ErrStorageChoiceRequired
		}
		left--
	}
	if left != 0 {
		return ErrStorageChoiceChanged
	}
	return nil
}

func (s *storageDecision) Initial() json.RawMessage { return s.initial }

func (s *storageDecision) Restore(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
	return s.restore(data)
}

// Select compares the confirmation with the database view under the quota
// lock. A missing decision cannot implicitly create a fresh space.
func (s *storageDecision) Select(row Record, offer *extwire.StorageOffer) (source string, request extwire.StorageRequestID, err error) {
	if offer == nil {
		if s.request == "" {
			return "", "", nil
		}
		return "", "", ErrStorageChoiceChanged
	}
	if s.request == "" {
		return "", "", ErrStorageChoiceRequired
	}
	offer = s.bind(row, s.preview, offer)
	if s.request == offer.EmptyRequestID {
		return "", "", nil
	}
	for _, item := range offer.Items {
		if s.request == item.RequestID {
			return item.Source, s.request, nil
		}
	}
	return "", "", ErrStorageChoiceChanged
}

// CheckStorageOffer binds an admin confirmation to this installation. The
// database calls it only for a retained source. A replay uses its receipt.
func (scope StorageScope) CheckStorageOffer(offer *extwire.StorageOffer, source, request string) error {
	if offer == nil {
		return ErrStorageChoiceChanged
	}
	policy := reconnectPolicy{manager: scope.ManagerID}
	for _, item := range policy.bind(*scope.Review, "", offer).Items {
		if item.Source == source && string(item.RequestID) == request {
			return nil
		}
	}
	return ErrStorageChoiceChanged
}
