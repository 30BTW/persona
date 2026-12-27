package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const connectionTool = "immich_connection_check"

var (
	errConnectionInput    = errors.New("omit the album or provide one exact Immich album ID")
	errConnectionChanged  = errors.New("the Immich connection changed, check again")
	errConnectionResponse = errors.New("Immich could not confirm read access")
)

func connectionDefinition() tool {
	return tool{
		Name:        connectionTool,
		Description: "Check Immich read access on request. Without an album, check whether the configured connection can list albums. With album_id, check access to that album and a single metadata result. Explain the returned steps in the user's language. Distinguish an empty album, missing access, throttling and a changed album. Never request a key in chat, infer write permission, share or download media.",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{"album_id": map[string]any{
				"type": "string", "format": "uuid", "description": "Optional exact album ID from immich_albums. Omit to check list access only.",
			}},
		},
	}
}

type connectionInput struct {
	Album string `json:"album_id"`
}

func parseConnection(raw json.RawMessage) (connectionInput, error) {
	var fields map[string]json.RawMessage
	if decodeStrictObject(raw, 1024, &fields, true, "album_id") != nil {
		return connectionInput{}, errConnectionInput
	}
	var q connectionInput
	if value, ok := fields["album_id"]; ok {
		if json.Unmarshal(value, &q.Album) != nil || !validAssetID(q.Album) {
			return connectionInput{}, errConnectionInput
		}
	}
	return q, nil
}

type accessResult string

const (
	accessConfigured    accessResult = "configured"
	accessOK            accessResult = "readable"
	accessEmpty         accessResult = "empty"
	accessUnverified    accessResult = "unverified"
	accessNotConfigured accessResult = "not_configured"
	accessDenied        accessResult = "check_key_or_permissions"
	accessNotFound      accessResult = "not_found"
	accessRateLimited   accessResult = "rate_limited"
	accessUnavailable   accessResult = "unavailable"
	accessInvalid       accessResult = "invalid_response"
	accessChanged       accessResult = "album_changed"
)

type accessStep struct {
	Operation string       `json:"operation"`
	Result    accessResult `json:"result"`
}

type accessReport struct {
	Scope  string       `json:"scope"`
	Steps  []accessStep `json:"steps"`
	Result accessResult `json:"result"`
}

func (r *accessReport) note(operation string, result accessResult) {
	r.Steps = append(r.Steps, accessStep{operation, result})
	r.Result = result
}

func accessFailure(err error) accessResult {
	switch {
	case errors.Is(err, errNotConfigured):
		return accessNotConfigured
	case errors.Is(err, errToken):
		return accessDenied
	case errors.Is(err, errRateLimited):
		return accessRateLimited
	case errors.Is(err, errNotFound):
		return accessNotFound
	case errors.Is(err, errUnavailable):
		return accessUnavailable
	case errors.Is(err, errTimelineMoved):
		return accessChanged
	default:
		return accessInvalid
	}
}

// Do not retain names or descriptions from the list. The existing
// transport caps response bytes. Bound the number of decoded rows too.
type albumProbe struct{ count int }

func (p *albumProbe) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return errConnectionResponse
	}
	count := 0
	for decoder.More() {
		if count >= 4096 {
			return errConnectionResponse
		}
		var row json.RawMessage
		if decoder.Decode(&row) != nil || checkStrictJSONObject(row, maxResponseBytes, true, false) != nil {
			return errConnectionResponse
		}
		var ref struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(row, &ref) != nil || !validAssetID(ref.ID) {
			return errConnectionResponse
		}
		count++
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
		return errConnectionResponse
	}
	p.count = count
	return nil
}

// Keep the last successful read while a request is in progress or has
// failed. Superseded clients and canceled calls cannot publish a result.
// Invalid local arguments are rejected before this boundary.
func (a *app) recordAlbumRead(ctx context.Context, c *client, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if live, _, _ := a.snapshot(); live != c {
		return errConnectionChanged
	}
	if errors.Is(err, errTimelineMoved) {
		return err
	}
	switch {
	case err == nil, errors.Is(err, errNotConfigured), errors.Is(err, errToken),
		errors.Is(err, errRateLimited), errors.Is(err, errNotFound), errors.Is(err, context.Canceled):
		a.record(c, err)
	case errors.Is(err, errUnavailable):
		a.record(c, errUnavailable)
	default:
		a.record(c, errConnectionResponse)
	}
	return err
}

func (a *app) connectionCheck(ctx context.Context, c *client, in connectionInput) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if live, _, _ := a.snapshot(); live != c {
		return "", errConnectionChanged
	}
	report := accessReport{Scope: "album_list"}
	if in.Album != "" {
		report.Scope = "album"
	}
	if !c.configured() {
		report.note("configuration", accessNotConfigured)
	} else {
		report.note("configuration", accessConfigured)
		err := a.checkAccess(ctx, c, in, &report)
		recordErr := a.recordAlbumRead(ctx, c, err)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(recordErr, errConnectionChanged) || errors.Is(recordErr, context.Canceled) {
			return "", recordErr
		}
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return "", errConnectionResponse
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if live, _, _ := a.snapshot(); live != c {
		return "", errConnectionChanged
	}
	return string(encoded), nil
}

func (a *app) checkAccess(ctx context.Context, c *client, in connectionInput, r *accessReport) error {
	failure := func(op string, err error) error { r.note(op, accessFailure(err)); return err }
	if in.Album == "" {
		var list albumProbe
		if err := c.do(ctx, http.MethodGet, "/albums", nil, &list); err != nil {
			return failure("list_albums", err)
		}
		if list.count == 0 {
			r.note("list_albums", accessEmpty)
		} else {
			r.note("list_albums", accessOK)
		}
		return nil
	}
	before, err := a.timelineVersion(ctx, c, in.Album)
	if err != nil {
		return failure("read_album", err)
	}
	r.note("read_album", accessOK)
	if live, _, _ := a.snapshot(); live != c {
		return errConnectionChanged
	}
	var sample timelineResponse
	if err := c.do(ctx, http.MethodPost, "/search/metadata", albumSearchBody(in.Album, 1, ""), &sample); err != nil {
		return failure("search_metadata", err)
	}
	rows := sample.Assets.Items
	if rows == nil || len(rows) > 1 || len(rows) == 1 && !validTimelineItem(rows[0]) {
		return failure("search_metadata", errConnectionResponse)
	}
	if len(rows) == 0 {
		r.note("search_metadata", accessEmpty)
	} else {
		r.note("search_metadata", accessOK)
	}
	after, err := a.timelineVersion(ctx, c, in.Album)
	if err != nil {
		return failure("recheck_album", err)
	}
	if before.Updated != after.Updated || *before.Size != *after.Size {
		return failure("recheck_album", errTimelineMoved)
	}
	r.note("recheck_album", accessOK)
	when, stampErr := time.Parse(time.RFC3339Nano, after.Updated)
	switch {
	case stampErr != nil || when.IsZero():
		r.Result = accessUnverified
	case len(rows) == 0 && sample.Assets.Next != nil && *sample.Assets.Next != "":
		r.Result = accessUnverified
	case (*after.Size == 0) != (len(rows) == 0):
		r.Result = accessUnverified
	case *after.Size == 0:
		r.Result = accessEmpty
	}
	return nil
}
