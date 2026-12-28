package storage

import (
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

// CommitRequest translates a wire commit request into the engine's typed, granted part request.
func CommitRequest(in wire.RecordsCommitParams, grant *extension.StoragePermission) (extension.RecordPartRequest, error) {
	fingerprint, err := extension.ParseRecordFingerprint(in.Fingerprint)
	if err != nil {
		return extension.RecordPartRequest{}, MapRecordError(err)
	}
	guards, err := CommitGuards(in.Guards)
	if err != nil {
		return extension.RecordPartRequest{}, err
	}
	ops, err := CommitOperations(in.Ops, grant)
	if err != nil {
		return extension.RecordPartRequest{}, err
	}
	body, err := extension.EncodeRecordPart(ops)
	if err != nil {
		return extension.RecordPartRequest{}, MapRecordError(err)
	}
	return extension.RecordPartRequest{
		RequestID: extension.RecordRequestID(in.RequestID), Fingerprint: fingerprint,
		PartIndex: in.PartIndex, PartCount: in.PartCount, OpCount: in.OpCount, TotalBytes: in.TotalBytes,
		Guards: guards, Body: body,
	}, nil
}

// CommitGuards translates a commit's guards, normalized. GuardsAllowed says whether a grant permits them.
func CommitGuards(in []wire.RecordGuard) ([]extension.RecordGuard, error) {
	guards := make([]extension.RecordGuard, 0, len(in))
	for _, guard := range in {
		seq, err := ParseRecordWireSequence(guard.ExpectedHighSeq)
		if err != nil {
			return nil, ErrInvalid
		}
		guards = append(guards, extension.RecordGuard{
			Collection: extension.RecordCollection(guard.Collection), ExpectedHighSeq: seq,
		})
	}
	guards, err := extension.NormalizeGuards(guards)
	if err != nil {
		return nil, MapRecordError(err)
	}
	return guards, nil
}

// CommitOperations translates a commit's operations, each of which grant must permit.
func CommitOperations(in []wire.RecordOperation, grant *extension.StoragePermission) ([]extension.RecordOperation, error) {
	ops := make([]extension.RecordOperation, 0, len(in))
	for _, op := range in {
		expected, err := ParseRecordWireSequence(op.ExpectedRevision)
		if err != nil {
			return nil, ErrInvalid
		}
		item := extension.RecordOperation{
			Collection: extension.RecordCollection(op.Collection), Key: extension.RecordLogicalKey(op.Key), Expected: extension.RecordRevision(expected),
		}
		switch op.Op {
		case "check":
			item.Op = extension.RecordOpCheck
			if op.SortKeyB64 != nil || op.DataB64 != nil {
				return nil, ErrInvalid
			}
		case "put":
			item.Op = extension.RecordOpPut
			if op.SortKeyB64 == nil || op.DataB64 == nil {
				return nil, ErrInvalid
			}
			if item.SortKey, err = DecodeRecordWireBytes(*op.SortKeyB64, extension.RecordSortKeyBytes); err != nil {
				return nil, ErrInvalid
			}
			if item.Data, err = DecodeRecordWireBytes(*op.DataB64, extension.RecordValueBytes); err != nil {
				return nil, ErrInvalid
			}
		case "remove":
			item.Op = extension.RecordOpRemove
			if op.SortKeyB64 != nil || op.DataB64 != nil {
				return nil, ErrInvalid
			}
		default:
			return nil, ErrInvalid
		}
		if !grant.AllowsRecord(item.Collection) {
			return nil, ErrDenied
		}
		if err := extension.ValidateOperation(item); err != nil {
			return nil, MapRecordError(err)
		}
		ops = append(ops, item)
	}
	return ops, nil
}

// GuardsAllowed reports whether the grant permits every guard collection.
func GuardsAllowed(grant *extension.StoragePermission, guards []extension.RecordGuard) bool {
	for _, guard := range guards {
		if !grant.AllowsRecord(guard.Collection) {
			return false
		}
	}
	return true
}
