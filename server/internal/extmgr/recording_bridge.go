package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Wave C5b recording document and narrow file transport (Tracking #36339).
//
// The eight kbdoc methods share the existing authenticated session Unix socket: no second listener and no Hub route.
// Every request resolves the current knowledge engine through the Assistant, so a changed KB directory is picked up
// without restarting the Manager. Live, hub-segment and raw speaker files stay behind an explicit filename whitelist;
// logical recording ids are converted to host paths only inside Core and never returned to the caller.

const recordingKBDocBodyMost = 16 << 20

// recordingBridgeProvider is the optional production capability carried by the Assistant's RecordingCapture value.
// Keeping it on that existing seam avoids a second composition-root path while preserving the capture's optional
// Lark capabilities in assistant/recording_host.go.
type recordingBridgeProvider interface {
	RecordingKBDocStore(ctx context.Context) (recordingwire.KBDocStore, error)
	RecordingCore(ctx context.Context) (any, error)
	RecordingAudioStore() (any, error)
	RecordingSessionPort() any
	RecordingTranscriptionBridgeTarget(ctx context.Context) (ref, pinnedInstall string, err error)
}

// startRecordingBridges starts the production host seams before any extension process can receive their environment.
// A missing provider (notably a build without the recording module) keeps the historical behavior. Individual listen
// failures are logged and leave the other Manager functionality untouched; no recording traffic is enabled here.
func (h *Manager) startRecordingBridges() {
	if h == nil || h.opts.RecordingCapture == nil {
		return
	}
	provider, ok := h.opts.RecordingCapture().(recordingBridgeProvider)
	if !ok || provider == nil {
		return
	}
	if h.opts.TranscriptionBridgeTarget == nil {
		h.opts.TranscriptionBridgeTarget = provider.RecordingTranscriptionBridgeTarget
	}
	if _, err := h.StartTranscriptionBridge("", recordingExtensionID); err != nil {
		h.logf("recording transcription bridge: %v", err)
	}
	if _, err := h.StartAudioBridge("", &recordingAudioDispatcher{provider: provider}, recordingExtensionID); err != nil {
		h.logf("recording audio bridge: %v", err)
	}
	rawSession := provider.RecordingSessionPort()
	port, ok := rawSession.(sessionBridgeBackend)
	if !ok {
		h.logf("recording session bridge: Assistant returned no compatible session port")
		return
	}
	session, err := h.StartSessionBridge("", port, recordingExtensionID)
	if err != nil {
		h.logf("recording session bridge: %v", err)
		return
	}
	session.setKBDocProvider(provider)
}

func (h *Manager) closeAudioBridge() {
	if h.audioBridge != nil {
		h.audioBridge.Close()
		h.audioBridge = nil
	}
}

func (h *Manager) closeTranscriptionBridge() {
	if h.transcriptionBridge != nil {
		h.transcriptionBridge.Close()
		h.transcriptionBridge = nil
	}
}

const recordingCaptureTokenEnv = "PERSONA_RECORDING_CAPTURE_TOKEN"

type trustedRecordingProxyContext struct{}

func withTrustedRecordingProxy(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), trustedRecordingProxyContext{}, true))
}

func trustedRecordingProxyRequest(r *http.Request) bool {
	trusted, _ := r.Context().Value(trustedRecordingProxyContext{}).(bool)
	return trusted
}

// bindRecordingCaptureToken mints a fresh credential each time the child environment is assembled. Only the recording
// extension receives it, and hp retains only the current run's value for the trusted declared-API proxy.
func (h *Manager) bindRecordingCaptureToken(hp *hubExtension, id string, spec *host.Spec) {
	if hp == nil || spec == nil || id != recordingExtensionID {
		return
	}
	previous := spec.StartEnv
	spec.StartEnv = func() []string {
		env := []string{}
		if previous != nil {
			env = append(env, previous()...)
		}
		token := randomBridgeToken()
		hp.recordingCaptureToken.Store(&token)
		return append(env, recordingCaptureTokenEnv+"="+token)
	}
}

func (b *sessionBridge) setKBDocProvider(provider recordingBridgeProvider) {
	b.mu.Lock()
	b.docs = provider
	b.mu.Unlock()
}

func (b *sessionBridge) recordingKBDocStore(ctx context.Context) (recordingwire.KBDocStore, error) {
	b.mu.Lock()
	provider := b.docs
	b.mu.Unlock()
	if provider == nil {
		return nil, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording document transport is not configured"}
	}
	return provider.RecordingKBDocStore(ctx)
}

func (b *sessionBridge) recordingCore(ctx context.Context) (any, error) {
	b.mu.Lock()
	provider := b.docs
	b.mu.Unlock()
	if provider == nil {
		return nil, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file transport is not configured"}
	}
	return provider.RecordingCore(ctx)
}

// recordingAudioDispatcher resolves the current PCM store for each operation instead of retaining the engine that
// happened to be open when the Manager started.
type recordingAudioDispatcher struct {
	provider interface {
		RecordingAudioStore() (any, error)
	}
}

func (d *recordingAudioDispatcher) backend() (audioRangeBackend, error) {
	raw, err := d.provider.RecordingAudioStore()
	if err != nil {
		return nil, err
	}
	backend, ok := raw.(audioRangeBackend)
	if !ok || backend == nil {
		return nil, errors.New("current knowledge base does not provide the audio range backend")
	}
	return backend, nil
}

func (d *recordingAudioDispatcher) AudioAppend(id string, from int64, pcm []byte) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioAppend(id, from, pcm)
}

func (d *recordingAudioDispatcher) AudioSync(id string) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioSync(id)
}

func (d *recordingAudioDispatcher) AudioPutRange(id string, from int64, pcm []byte) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioPutRange(id, from, pcm)
}

func (d *recordingAudioDispatcher) AudioReadRange(id string, from, maxBytes int64) (kb.AudioRangeRead, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeRead{}, err
	}
	return backend.AudioReadRange(id, from, maxBytes)
}

func (d *recordingAudioDispatcher) AudioState(id string) (kb.AudioRangeState, error) {
	backend, err := d.backend()
	if err != nil {
		return kb.AudioRangeState{}, err
	}
	return backend.AudioState(id)
}

func (d *recordingAudioDispatcher) AudioMarkFinal(id string) error {
	backend, err := d.backend()
	if err != nil {
		return err
	}
	return backend.AudioMarkFinal(id)
}

func (d *recordingAudioDispatcher) AudioDelete(id string) error {
	backend, err := d.backend()
	if err != nil {
		return err
	}
	return backend.AudioDelete(id)
}

func decodeRecordingKBDocRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, recordingKBDocBodyMost+1)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeDomainBridgeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "recording document request exceeds the transport limit")
		} else {
			writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON recording document request")
		}
		return false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "one JSON value per request")
		return false
	}
	return true
}

// serveRecordingKBDoc shares method/auth/body/error handling across the eight thin method forwarders.
func serveRecordingKBDoc[Req, Out any](b *sessionBridge, w http.ResponseWriter, r *http.Request,
	invoke func(context.Context, recordingwire.KBDocStore, Req) (Out, error)) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req Req
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return
	}
	store, err := b.recordingKBDocStore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	out, err := invoke(r.Context(), store, req)
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

type recordingKBUpdateBookRequest struct {
	DomainID kbdoc.DomainID  `json:"domain_id"`
	Patch    kbdoc.BookPatch `json:"patch"`
}

type recordingKBPutAssetRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Asset    kbdoc.AssetPut `json:"asset"`
}

type recordingKBGetAssetRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	AssetID  kbdoc.AssetID  `json:"asset_id"`
	Offset   int64          `json:"offset"`
	Max      int64          `json:"max"`
}

type recordingKBReadSnapshotRequest struct {
	DomainID kbdoc.DomainID  `json:"domain_id"`
	Parts    []kbdoc.DocKind `json:"parts,omitempty"`
}

type recordingKBReadPartRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Kind     kbdoc.DocKind  `json:"kind"`
}

type recordingKBReadBookRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Book     kbdoc.BookName `json:"book"`
}

type recordingKBUpdateBookResponse struct {
	Revision int64 `json:"revision"`
}

func (b *sessionBridge) registerRecordingKBDocRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/recording/kbdoc/commit", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req kbdoc.Commit) (kbdoc.CommitReceipt, error) {
			for i, asset := range req.Assets {
				if len(asset.Data) > kbdoc.MaxAssetBytes {
					return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams,
						Field: "assets[" + fmt.Sprintf("%d", i) + "].data", Message: "exceeds the 1 MiB asset limit"}
				}
			}
			return store.Commit(ctx, req)
		})
	})
	mux.HandleFunc("/recording/kbdoc/update-book", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBUpdateBookRequest) (recordingKBUpdateBookResponse, error) {
			revision, err := store.UpdateBook(ctx, req.DomainID, req.Patch)
			return recordingKBUpdateBookResponse{Revision: revision}, err
		})
	})
	mux.HandleFunc("/recording/kbdoc/put-asset", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBPutAssetRequest) (kbdoc.AssetRef, error) {
			if len(req.Asset.Data) > kbdoc.MaxAssetBytes {
				return kbdoc.AssetRef{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "data", Message: "exceeds the 1 MiB asset limit"}
			}
			return store.PutAsset(ctx, req.DomainID, req.Asset)
		})
	})
	mux.HandleFunc("/recording/kbdoc/get-asset", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBGetAssetRequest) (kbdoc.AssetChunk, error) {
			return store.GetAsset(ctx, req.DomainID, req.AssetID, req.Offset, req.Max)
		})
	})
	mux.HandleFunc("/recording/kbdoc/read-snapshot", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBReadSnapshotRequest) (kbdoc.Snapshot, error) {
			return store.ReadSnapshot(ctx, req.DomainID, req.Parts...)
		})
	})
	mux.HandleFunc("/recording/kbdoc/read-part", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBReadPartRequest) (kbdoc.DocPart, error) {
			return store.ReadPart(ctx, req.DomainID, req.Kind)
		})
	})
	mux.HandleFunc("/recording/kbdoc/read-book", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBReadBookRequest) (kbdoc.BookPatch, error) {
			return store.ReadBook(ctx, req.DomainID, req.Book)
		})
	})
	mux.HandleFunc("/recording/kbdoc/list", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req kbdoc.ListQuery) (kbdoc.ListPage, error) {
			return store.List(ctx, req)
		})
	})
	mux.HandleFunc("/recording/kbdoc/aux/read", b.handleRecordingAuxRead)
	mux.HandleFunc("/recording/kbdoc/aux/write", b.handleRecordingAuxWrite)
	mux.HandleFunc("/recording/kbdoc/day-audio/read", b.handleRecordingDayAudioRead)
	mux.HandleFunc("/recording/kbdoc/day-audio/seal", b.handleRecordingDayAudioSeal)
	mux.HandleFunc("/recording/kbdoc/day-audio/ack", b.handleRecordingDayAudioAck)
}

type recordingKBDocErrorWire struct {
	Error   kbdoc.ErrorCode `json:"error"`
	Message string          `json:"message"`
	Field   string          `json:"field,omitempty"`
}

func writeRecordingKBDocError(w http.ResponseWriter, err error) {
	code := kbdoc.ErrorCodeOf(err)
	status := http.StatusServiceUnavailable
	message := "knowledge base is unavailable"
	switch code {
	case kbdoc.CodeInvalidParams:
		status = http.StatusBadRequest
		message = "invalid recording document request"
	case kbdoc.CodeNotFound:
		status = http.StatusNotFound
		message = "recording document was not found"
	case kbdoc.CodeConflict:
		status = http.StatusConflict
		message = "recording document revision or idempotency key conflicts"
	case kbdoc.CodeUnavailable:
		status = http.StatusServiceUnavailable
		message = "knowledge base is read-only or unavailable"
	default:
		code = kbdoc.CodeUnavailable
	}
	field := ""
	var docErr *kbdoc.Error
	if errors.As(err, &docErr) && code == kbdoc.CodeInvalidParams {
		field = docErr.Field
		if docErr.Message != "" {
			message = docErr.Message
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(recordingKBDocErrorWire{Error: code, Message: message, Field: field})
}

const recordingAuxMost = 16 << 20

func recordingAuxFile(raw string) (recordingwire.File, bool) {
	switch recordingwire.File(raw) {
	case recordingwire.FileLive, recordingwire.FileHubSegments, recordingwire.FileSpeakerTurns:
		return recordingwire.File(raw), true
	default:
		return "", false
	}
}

type recordingAuxReadRequest struct {
	DomainID string `json:"domain_id"`
	File     string `json:"file"`
}

type recordingAuxReadResponse struct {
	Found  bool   `json:"found"`
	Data   []byte `json:"data,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type recordingAuxWriteRequest struct {
	DomainID    string `json:"domain_id"`
	File        string `json:"file"`
	Data        []byte `json:"data"`
	ExpectedSHA string `json:"expected_sha256,omitempty"`
	CreateOnly  bool   `json:"create_only,omitempty"`
}

type recordingAuxWriteResponse struct {
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

func recordingAuxIDAndFile(rawID, rawFile string) (recordingwire.ID, recordingwire.File, error) {
	id, ok := recordingwire.ParseID(rawID)
	if !ok {
		return "", "", &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "domain_id", Message: "must be a recording id"}
	}
	file, ok := recordingAuxFile(rawFile)
	if !ok {
		return "", "", &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "file", Message: "must be live.json, hub_segments.json or speaker_turns.json"}
	}
	return id, file, nil
}

type recordingAuxCore interface {
	Recording(id recordingwire.ID) (*recordingwire.Recording, bool)
	Tombstoned(id recordingwire.ID) bool
	ReadOnly() bool
	Path(id recordingwire.ID, file recordingwire.File) string
	Locks() recordingwire.Locks
	WriteDurable(path string, data []byte) error
	Notify(id recordingwire.ID, what recordingwire.Change)
	MeetingChanged(id recordingwire.ID, parts []recordingwire.MeetingPart)
}

type recordingDayAudioCore interface {
	kb.DayAudioStateCore
	Now() time.Time
}

func recordingAuxExists(core recordingAuxCore, id recordingwire.ID) bool {
	if core.Tombstoned(id) {
		return false
	}
	_, ok := core.Recording(id)
	return ok
}

func recordingFileSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (b *sessionBridge) handleRecordingAuxRead(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req recordingAuxReadRequest
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return
	}
	id, file, err := recordingAuxIDAndFile(req.DomainID, req.File)
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	rawCore, err := b.recordingCore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	core, ok := rawCore.(recordingAuxCore)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "current knowledge base does not support recording files"})
		return
	}
	if !recordingAuxExists(core, id) {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id", Message: "recording was not found"})
		return
	}
	locks := core.Locks()
	locks.FilesRead.Lock()
	defer locks.FilesRead.Unlock()
	f, err := os.Open(core.Path(id, file))
	if errors.Is(err, os.ErrNotExist) {
		writeSessionResult(w, http.StatusOK, recordingAuxReadResponse{})
		return
	}
	if err != nil {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file cannot be read"})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, recordingAuxMost+1))
	if err != nil || len(data) > recordingAuxMost {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file cannot be read within the transport limit"})
		return
	}
	writeSessionResult(w, http.StatusOK, recordingAuxReadResponse{Found: true, Data: data, SHA256: recordingFileSHA(data)})
}

func (b *sessionBridge) handleRecordingAuxWrite(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	if _, ok := b.authorize(w, r); !ok {
		return
	}
	var req recordingAuxWriteRequest
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return
	}
	id, file, err := recordingAuxIDAndFile(req.DomainID, req.File)
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	if len(req.Data) > recordingAuxMost {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "data", Message: "exceeds the recording-file transport limit"})
		return
	}
	rawCore, err := b.recordingCore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	core, ok := rawCore.(recordingAuxCore)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "current knowledge base does not support recording files"})
		return
	}
	if core.ReadOnly() {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "knowledge base is read-only"})
		return
	}
	if !recordingAuxExists(core, id) {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id", Message: "recording was not found"})
		return
	}
	locks := core.Locks()
	locks.Files.Lock()
	path := core.Path(id, file)
	current, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		locks.Files.Unlock()
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file cannot be read for compare-and-swap"})
		return
	}
	exists := readErr == nil
	if req.CreateOnly && exists {
		locks.Files.Unlock()
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "create_only", Message: "recording file already exists"})
		return
	}
	if req.ExpectedSHA != "" {
		if !exists || !strings.EqualFold(req.ExpectedSHA, recordingFileSHA(current)) {
			locks.Files.Unlock()
			writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "expected_sha256", Message: "recording file changed since the caller read it"})
			return
		}
	}
	if err := core.WriteDurable(path, req.Data); err != nil {
		locks.Files.Unlock()
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file was not durably written"})
		return
	}
	locks.Files.Unlock()
	parts := []recordingwire.MeetingPart{recordingwire.MeetingPartLines}
	switch file {
	case recordingwire.FileHubSegments:
		core.Notify(id, recordingwire.ChangeMessages)
		parts = []recordingwire.MeetingPart{recordingwire.MeetingPartTranscription}
	case recordingwire.FileSpeakerTurns:
		parts = []recordingwire.MeetingPart{recordingwire.MeetingPartSpeakers}
	}
	core.MeetingChanged(id, parts)
	writeSessionResult(w, http.StatusOK, recordingAuxWriteResponse{SHA256: recordingFileSHA(req.Data), Bytes: len(req.Data)})
}

type recordingDayAudioRequest struct {
	DomainID string       `json:"domain_id"`
	Held     [][2]float64 `json:"held,omitempty"`
}

type recordingDayAudioMetaWire struct {
	Until          time.Time `json:"until,omitzero"`
	UploadComplete bool      `json:"upload_complete"`
	SealedAt       time.Time `json:"sealed_at,omitzero"`
}

func recordingDayAudioMeta(meta recordingwire.AudioStagingMeta) recordingDayAudioMetaWire {
	return recordingDayAudioMetaWire{Until: meta.Until, UploadComplete: meta.UploadComplete, SealedAt: meta.SealedAt}
}

type recordingDayAudioSealResponse struct {
	Held    [][2]float64              `json:"held"`
	Meta    recordingDayAudioMetaWire `json:"meta"`
	Changed bool                      `json:"changed"`
}

func (b *sessionBridge) recordingDayAudio(w http.ResponseWriter, r *http.Request) (recordingDayAudioCore, kb.DayAudioStateCore, recordingwire.ID, recordingDayAudioRequest, bool) {
	if !requireMethod(w, r, http.MethodPost) {
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	if _, ok := b.authorize(w, r); !ok {
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	var req recordingDayAudioRequest
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	id, ok := recordingwire.ParseID(req.DomainID)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "domain_id", Message: "must be a recording id"})
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	rawCore, err := b.recordingCore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	core, ok := rawCore.(recordingDayAudioCore)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "current knowledge base has no day-audio state"})
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	// The decoded Held payload is returned to the acknowledgement handler; read and seal ignore it.
	return core, core, id, req, true
}

func (b *sessionBridge) handleRecordingDayAudioRead(w http.ResponseWriter, r *http.Request) {
	core, dayAudio, id, _, ok := b.recordingDayAudio(w, r)
	if !ok {
		return
	}
	meta, err := dayAudio.ReadDayAudioState(id, core.Now())
	if err != nil {
		writeRecordingDayAudioError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, recordingDayAudioMeta(meta))
}

func (b *sessionBridge) handleRecordingDayAudioSeal(w http.ResponseWriter, r *http.Request) {
	core, dayAudio, id, _, ok := b.recordingDayAudio(w, r)
	if !ok {
		return
	}
	held, meta, changed, err := dayAudio.SealDayAudioState(id, core.Now())
	if err != nil {
		writeRecordingDayAudioError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, recordingDayAudioSealResponse{Held: held, Meta: recordingDayAudioMeta(meta), Changed: changed})
}

func (b *sessionBridge) handleRecordingDayAudioAck(w http.ResponseWriter, r *http.Request) {
	core, dayAudio, id, req, ok := b.recordingDayAudio(w, r)
	if !ok {
		return
	}
	if err := dayAudio.AckDayAudioState(id, req.Held, core.Now()); err != nil {
		writeRecordingDayAudioError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionOKResponse{OK: true})
}

func writeRecordingDayAudioError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, kb.ErrNotFound):
		writeDomainBridgeError(w, http.StatusNotFound, "not_found", "recording was not found")
	case errors.Is(err, recordingwire.ErrNoDayAudio):
		writeDomainBridgeError(w, http.StatusConflict, "no_day_audio", "recording has no active day-audio window")
	case errors.Is(err, recordingwire.ErrAudioChanged):
		writeDomainBridgeError(w, http.StatusConflict, "audio_changed", "day-audio spans changed since they were read")
	case errors.Is(err, recordingwire.ErrTranscriptionFinal):
		writeDomainBridgeError(w, http.StatusConflict, "final", "day-audio window is already final")
	case errors.Is(err, recordingwire.ErrTranscriptExpired):
		writeDomainBridgeError(w, http.StatusGone, "expired", "recording has expired")
	case errors.Is(err, kb.ErrReadOnly):
		writeDomainBridgeError(w, http.StatusForbidden, "kb_read_only", "knowledge base is read-only")
	default:
		writeDomainBridgeError(w, http.StatusServiceUnavailable, "kb_unavailable", "day-audio state is unavailable")
	}
}
