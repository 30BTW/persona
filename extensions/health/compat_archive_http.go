package main

import (
	"compress/gzip"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/archive"
)

const compatArchivePrefix = compatPrefix + "/assistant/health/archive"

func (svc *service) registerCompatArchiveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+compatArchivePrefix+"/batches", svc.compatPostArchiveBatch)
	mux.HandleFunc("GET "+compatArchivePrefix+"/batches/{id}", svc.compatGetArchiveBatch)
	mux.HandleFunc("GET "+compatArchivePrefix+"/changes", svc.compatGetArchiveChanges)
	mux.HandleFunc("GET "+compatArchivePrefix+"/samples", svc.compatGetArchiveSamples)
	mux.HandleFunc("GET "+compatArchivePrefix+"/status", svc.compatGetArchiveStatus)
	mux.HandleFunc("GET "+compatArchivePrefix+"/settings", svc.compatGetArchiveSettings)
	mux.HandleFunc("PUT "+compatArchivePrefix+"/settings", svc.compatPutArchiveSettings)
}

func compatArchiveReadStatus(err error) int {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func compatReadArchiveBody(w http.ResponseWriter, r *http.Request) ([]byte, int) {
	switch encoding := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); encoding {
	case "", "identity":
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, archive.MaxDecoded))
		if err != nil {
			return nil, compatArchiveReadStatus(err)
		}
		return body, 0
	case "gzip":
		zr, err := gzip.NewReader(http.MaxBytesReader(w, r.Body, archive.MaxCompressed))
		if err != nil {
			return nil, compatArchiveReadStatus(err)
		}
		body, readErr := io.ReadAll(io.LimitReader(zr, archive.MaxDecoded+1))
		closeErr := zr.Close()
		if readErr != nil {
			return nil, compatArchiveReadStatus(readErr)
		}
		if closeErr != nil {
			return nil, http.StatusBadRequest
		}
		if len(body) > archive.MaxDecoded {
			return nil, http.StatusRequestEntityTooLarge
		}
		return body, 0
	default:
		return nil, http.StatusUnsupportedMediaType
	}
}

func (svc *service) compatPostArchiveBatch(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	body, status := compatReadArchiveBody(w, r)
	if status != 0 {
		compatWriteError(w, status, "invalid_health_archive_batch", compatMessage(lang, "compat.error.archive_batch"))
		return
	}
	a := svc.currentArchive()
	if a == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	result, err := a.SubmitPayload(r.Context(), body, "")
	if err != nil {
		switch {
		case errors.Is(err, archive.ErrDisabled):
			compatWriteError(w, http.StatusConflict, "health_archive_disabled", compatMessage(lang, "compat.error.archive_disabled"))
		case errors.Is(err, archive.ErrPayloadTooLarge):
			compatWriteError(w, http.StatusRequestEntityTooLarge, "invalid_health_archive_batch", compatMessage(lang, "compat.error.archive_batch"))
		case errors.Is(err, archive.ErrUnsupportedEncoding), errors.Is(err, archive.ErrInvalidBatch):
			compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_batch", compatMessage(lang, "compat.error.archive_batch"))
		case errors.Is(err, archive.ErrUnavailable):
			compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		default:
			compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		}
		return
	}
	svc.invalidateHome()
	compatWriteJSON(w, http.StatusOK, result)
}

func (svc *service) compatGetArchiveBatch(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	id := r.PathValue("id")
	if !archive.ValidBatchID(id) {
		compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_query", compatMessage(lang, "compat.error.archive_query"))
		return
	}
	a := svc.currentArchive()
	if a == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	status, ok, err := a.Batch(r.Context(), archive.BatchID(id))
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	if !ok {
		compatWriteError(w, http.StatusNotFound, "not_found", compatMessage(lang, "compat.error.archive_not_found"))
		return
	}
	compatWriteJSON(w, http.StatusOK, status)
}

func compatArchiveLimit(r *http.Request) (int, bool) {
	value, ok := compatQueryInt(r, "limit", archive.DefaultPageLimit, 1, archive.MaxPageLimit)
	return int(value), ok
}

func (svc *service) compatGetArchiveChanges(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	after, afterOK := compatQueryInt(r, "after", 0, 0, math.MaxInt64)
	limit, limitOK := compatArchiveLimit(r)
	var types []archive.SampleType
	query := r.URL.Query()
	if query.Has("types") {
		raw := query.Get("types")
		if raw == "" {
			limitOK = false
		} else {
			for _, item := range strings.Split(raw, ",") {
				of := archive.SampleType(strings.TrimSpace(item))
				if !of.Valid() || len(types) >= 200 {
					limitOK = false
					break
				}
				types = append(types, of)
			}
		}
	}
	if !afterOK || !limitOK {
		compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_query", compatMessage(lang, "compat.error.archive_query"))
		return
	}
	a := svc.currentArchive()
	if a == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	page, err := a.Changes(r.Context(), archive.Seq(after), limit, types)
	if err != nil {
		if errors.Is(err, archive.ErrInvalidQuery) || errors.Is(err, archive.ErrInvalidCursor) {
			compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_query", compatMessage(lang, "compat.error.archive_query"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	if page.Changes == nil {
		page.Changes = []archive.Sample{}
	}
	compatWriteJSON(w, http.StatusOK, page)
}

func compatArchiveTime(r *http.Request, name string) (time.Time, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return time.Time{}, true
	}
	value, err := time.Parse(time.RFC3339Nano, raw)
	return value.UTC(), err == nil
}

func (svc *service) compatGetArchiveSamples(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	query := r.URL.Query()
	of := archive.SampleType(query.Get("type"))
	from, fromOK := compatArchiveTime(r, "start")
	until, untilOK := compatArchiveTime(r, "end")
	limit, limitOK := compatArchiveLimit(r)
	includeDeleted := false
	var deletedErr error
	if query.Has("include_deleted") {
		includeDeleted, deletedErr = strconv.ParseBool(query.Get("include_deleted"))
	}
	cursor := query.Get("cursor")
	_, _, cursorOK := archive.ParseCursor(cursor)
	if cursor == "" {
		cursorOK = true
	}
	if !of.Valid() || !fromOK || !untilOK || !limitOK || deletedErr != nil ||
		!from.IsZero() && !until.IsZero() && !from.Before(until) || !cursorOK {
		compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_query", compatMessage(lang, "compat.error.archive_query"))
		return
	}
	a := svc.currentArchive()
	if a == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	page, err := a.Samples(r.Context(), archive.SampleQuery{
		Of: of, From: from, Until: until, Cursor: cursor, Limit: limit, IncludeDeleted: includeDeleted,
	})
	if err != nil {
		if errors.Is(err, archive.ErrInvalidQuery) || errors.Is(err, archive.ErrInvalidCursor) {
			compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_query", compatMessage(lang, "compat.error.archive_query"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	if page.Samples == nil {
		page.Samples = []archive.Sample{}
	}
	compatWriteJSON(w, http.StatusOK, page)
}

func (svc *service) compatGetArchiveStatus(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	a := svc.currentArchive()
	if a == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	status, err := a.Status(r.Context())
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	if status.Types == nil {
		status.Types = []archive.TypeTotal{}
	}
	if status.Streams == nil {
		status.Streams = []archive.StreamStatus{}
	}
	compatWriteJSON(w, http.StatusOK, status)
}

func (svc *service) compatGetArchiveSettings(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	a := svc.currentArchive()
	if a == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	settings, err := a.Settings(r.Context())
	if err != nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	compatWriteJSON(w, http.StatusOK, settings)
}

func (svc *service) compatPutArchiveSettings(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req struct {
		Enabled  *bool  `json:"enabled"`
		Revision *int64 `json:"revision"`
	}
	if err := compatDecodeJSON(r, w, 4<<10, &req, true, true); err != nil ||
		req.Enabled == nil || req.Revision == nil || *req.Revision < 0 {
		compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_settings", compatMessage(lang, "compat.error.archive_settings"))
		return
	}
	a := svc.currentArchive()
	if a == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	settings, err := a.SetEnabled(r.Context(), *req.Revision, *req.Enabled)
	if err != nil {
		if errors.Is(err, archive.ErrRevisionConflict) {
			var conflict *archive.RevisionConflict
			if errors.As(err, &conflict) {
				settings = conflict.Current
			} else if current, readErr := a.Settings(r.Context()); readErr == nil {
				settings = current
			} else {
				compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
				return
			}
			compatWriteJSON(w, http.StatusConflict, struct {
				Error    string           `json:"error"`
				Code     string           `json:"code"`
				Settings archive.Settings `json:"settings"`
			}{Error: compatMessage(lang, "compat.error.archive_conflict"), Code: "revision_conflict", Settings: settings})
			return
		}
		if errors.Is(err, archive.ErrInvalidQuery) {
			compatWriteError(w, http.StatusBadRequest, "invalid_health_archive_settings", compatMessage(lang, "compat.error.archive_settings"))
			return
		}
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.archive_unavailable"))
		return
	}
	svc.invalidateHome()
	compatWriteJSON(w, http.StatusOK, settings)
}
