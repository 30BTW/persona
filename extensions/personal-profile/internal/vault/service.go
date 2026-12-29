package vault

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

type SnapshotStore interface {
	Load() (payload []byte, version uint64, exists bool, err error)
	Save(expectedVersion uint64, payload []byte) (newVersion uint64, err error)
}

var ErrConflict = errors.New("vault version changed")

type RequestLedger struct {
	mu                sync.Mutex
	uncertain         map[string]bool
	uncertainOrder    []string
	plaintextReqs     map[string]struct{}
	plaintextOrder    []string
	plaintextInFlight map[string]chan struct{}
}

// NewRequestLedger creates a bounded in-memory replay ledger shared across
// Service instances for the same vault.
func NewRequestLedger() *RequestLedger {
	return &RequestLedger{}
}

func (ledger *RequestLedger) isUncertain(requestID string) bool {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	return ledger.uncertain[requestID]
}

func (ledger *RequestLedger) recordUncertain(requestID string) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if ledger.uncertain == nil {
		ledger.uncertain = make(map[string]bool)
	}
	if ledger.uncertain[requestID] {
		return
	}
	if len(ledger.uncertainOrder) >= maxUncertainRequests {
		evict := ledger.uncertainOrder[0]
		delete(ledger.uncertain, evict)
		copy(ledger.uncertainOrder, ledger.uncertainOrder[1:])
		ledger.uncertainOrder[len(ledger.uncertainOrder)-1] = requestID
	} else {
		ledger.uncertainOrder = append(ledger.uncertainOrder, requestID)
	}
	ledger.uncertain[requestID] = true
}

func (ledger *RequestLedger) reservePlaintext(requestID string) (chan struct{}, error) {
	for {
		ledger.mu.Lock()
		if _, used := ledger.plaintextReqs[requestID]; used {
			ledger.mu.Unlock()
			return nil, ErrReplay
		}
		if wait, pending := ledger.plaintextInFlight[requestID]; pending {
			ledger.mu.Unlock()
			<-wait
			continue
		}
		done := make(chan struct{})
		if ledger.plaintextInFlight == nil {
			ledger.plaintextInFlight = make(map[string]chan struct{})
		}
		ledger.plaintextInFlight[requestID] = done
		ledger.mu.Unlock()
		return done, nil
	}
}

func (ledger *RequestLedger) commitPlaintext(requestID string, done chan struct{}) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	delete(ledger.plaintextInFlight, requestID)
	if ledger.plaintextReqs == nil {
		ledger.plaintextReqs = make(map[string]struct{})
	}
	if _, exists := ledger.plaintextReqs[requestID]; !exists {
		if len(ledger.plaintextOrder) >= maxPlaintextRequests {
			evict := ledger.plaintextOrder[0]
			delete(ledger.plaintextReqs, evict)
			copy(ledger.plaintextOrder, ledger.plaintextOrder[1:])
			ledger.plaintextOrder[len(ledger.plaintextOrder)-1] = requestID
		} else {
			ledger.plaintextOrder = append(ledger.plaintextOrder, requestID)
		}
		ledger.plaintextReqs[requestID] = struct{}{}
	}
	close(done)
}

func (ledger *RequestLedger) abortPlaintext(requestID string, done chan struct{}) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	delete(ledger.plaintextInFlight, requestID)
	close(done)
}

type Service struct {
	store   SnapshotStore
	now     func() time.Time
	draftMu sync.Mutex
	drafts  map[string]pendingDraft
	ledger  *RequestLedger
}

func NewService(store SnapshotStore) *Service {
	return NewServiceWithLedger(store, nil)
}

// NewServiceWithLedger binds a Service to a caller-managed RequestLedger so
// one-time reveal replay protection and uncertain draft tracking persist across
// lock/unlock and reload cycles on the same vault.
func NewServiceWithLedger(store SnapshotStore, ledger *RequestLedger) *Service {
	if ledger == nil {
		ledger = NewRequestLedger()
	}
	return &Service{store: store, now: time.Now, drafts: make(map[string]pendingDraft), ledger: ledger}
}

type Change struct {
	Subject *Subject `json:"subject,omitempty"`
	Record  *Record  `json:"record,omitempty"`
	Profile *Profile `json:"profile,omitempty"`
}

type AuditEvent struct {
	At     time.Time `json:"at"`
	Actor  Actor     `json:"actor"`
	Action string    `json:"action"`
}

type snapshot struct {
	Schema          int                   `json:"schema"`
	Subjects        map[string]Subject    `json:"subjects"`
	Records         map[string]Record     `json:"records"`
	CustomTypes     map[string]CustomType `json:"custom_types,omitempty"`
	Profiles        map[string]Profile    `json:"profiles"`
	Audit           []AuditEvent          `json:"audit,omitempty"`
	AppliedRequests map[string]bool       `json:"applied_requests,omitempty"`
	CopyPreferences map[string][]string   `json:"copy_preferences,omitempty"`
}

func (state *snapshot) validate() error {
	if state.Schema != 1 || state.Subjects == nil || state.Records == nil || state.Profiles == nil {
		return ErrInvalid
	}
	for id, ct := range state.CustomTypes {
		if id != ct.ID || ct.validate() != nil {
			return ErrInvalid
		}
	}
	for id, fields := range state.CopyPreferences {
		keys, err := state.normalizeCopyPreference(id, fields)
		if err != nil || len(fields) == 0 || len(keys) != len(fields) {
			return ErrInvalid
		}
	}
	for id, subject := range state.Subjects {
		if id == "" || subject.ID != id || strings.TrimSpace(subject.Title) == "" || (subject.Kind != Person && subject.Kind != Organization) {
			return ErrInvalid
		}
	}
	for id, record := range state.Records {
		if id == "" || record.ID != id || strings.TrimSpace(record.Title) == "" || state.Subjects[record.SubjectID].ID == "" {
			return ErrInvalid
		}
		if _, err := record.fields(state.CustomTypes); err != nil {
			return err
		}
	}
	for id, profile := range state.Profiles {
		if id == "" || profile.ID != id || strings.TrimSpace(profile.Title) == "" {
			return ErrInvalid
		}
		if _, err := profile.fields(state.Records); err != nil {
			return err
		}
	}
	return nil
}

func (service *Service) load() (*snapshot, uint64, error) {
	payload, version, exists, err := service.store.Load()
	if err != nil {
		return nil, 0, err
	}
	defer clear(payload)
	if !exists {
		return &snapshot{Schema: 1, Subjects: map[string]Subject{}, Records: map[string]Record{}, Profiles: map[string]Profile{}}, version, nil
	}
	var state snapshot
	if json.Unmarshal(payload, &state) != nil || state.validate() != nil {
		return nil, 0, ErrInvalid
	}
	return &state, version, nil
}

func (service *Service) loadAt(expectedVersion uint64) (*snapshot, error) {
	state, version, err := service.load()
	if err != nil {
		return nil, err
	}
	if version != expectedVersion {
		return nil, ErrConflict
	}
	return state, nil
}

func (state *snapshot) apply(actor Actor, change Change, now time.Time) (string, error) {
	var action string
	switch {
	case change.Subject != nil && change.Record == nil && change.Profile == nil:
		state.Subjects[change.Subject.ID] = *change.Subject
		action = "save_subject"
	case change.Record != nil && change.Subject == nil && change.Profile == nil:
		record := *change.Record
		if record.Sensitivity != Inherit || len(record.FieldSensitivity) != 0 {
			return "", ErrForbidden
		}
		if actor == ActorOwnerUI {
			record.AutoTitle = false
		}
		if err := state.putRecord(actor, record, now); err != nil {
			return "", err
		}
		action = "save_record"
	case change.Profile != nil && change.Subject == nil && change.Record == nil:
		state.Profiles[change.Profile.ID] = *change.Profile
		action = "save_profile"
	default:
		return "", ErrInvalid
	}
	return action, state.validate()
}

func (state *snapshot) putRecord(actor Actor, record Record, now time.Time) error {
	prior, exists := state.Records[record.ID]
	record.CreatedAt, record.UpdatedAt = now, now
	if exists {
		if prior.TemplateID != record.TemplateID {
			return ErrInvalid
		}
		record.CreatedAt = prior.CreatedAt
		record.Sensitivity = prior.Sensitivity
		record.FieldSensitivity = maps.Clone(prior.FieldSensitivity)
		maps.DeleteFunc(record.FieldSensitivity, func(key string, _ Sensitivity) bool { return record.Fields[key] == "" })
		if len(record.FieldSensitivity) == 0 {
			record.FieldSensitivity = nil
		}
	}
	if actor == ActorAssistant && (prior.hasSecret(state.CustomTypes) || record.hasSecret(state.CustomTypes)) {
		return ErrForbidden
	}
	if record.AutoTitle || strings.TrimSpace(record.Title) == "" {
		record.Title = record.derivedTitle(state.CustomTypes, false)
		record.AutoTitle = true
	}
	if record.TemplateID == "custom" && record.hasCredential(customCredential) {
		return ErrForbidden
	}
	state.Records[record.ID] = record
	return nil
}

func (service *Service) commit(state *snapshot, expectedVersion uint64, actor Actor, action string) (uint64, error) {
	state.Audit = append(state.Audit, AuditEvent{service.now().UTC(), actor, action})
	const auditLimit = 100
	if len(state.Audit) > auditLimit {
		state.Audit = state.Audit[len(state.Audit)-auditLimit:]
	}
	payload, err := json.Marshal(state)
	if err != nil {
		return 0, ErrInvalid
	}
	defer clear(payload)
	return service.store.Save(expectedVersion, payload)
}

func (service *Service) Save(actor Actor, expectedVersion uint64, change Change) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	action, err := state.apply(actor, change, service.now().UTC())
	if err != nil {
		return 0, err
	}
	return service.commit(state, expectedVersion, actor, action)
}

// SaveRecord saves a record atomically, provisioning the default Myself subject
// in the same snapshot when no subject exists yet and no explicit subject ID
// was provided. Rejected record writes never persist a partial subject.
func (service *Service) SaveRecord(actor Actor, expectedVersion uint64, record Record, defaultSelfTitle string) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	if record.SubjectID == "" || (record.SubjectID == selfID && len(state.Subjects) == 0) {
		if len(state.Subjects) > 0 {
			if _, ok := state.Subjects[selfID]; ok {
				record.SubjectID = selfID
			} else {
				subjects := slices.SortedFunc(maps.Values(state.Subjects), func(left, right Subject) int {
					return cmp.Or(cmp.Compare(left.Title, right.Title), cmp.Compare(left.ID, right.ID))
				})
				record.SubjectID = subjects[0].ID
			}
		} else {
			record.SubjectID = selfID
			title := strings.TrimSpace(defaultSelfTitle)
			if title == "" {
				title = "本人"
			}
			state.Subjects[selfID] = Subject{ID: selfID, Kind: Person, Title: title}
		}
	}
	action, err := state.apply(actor, Change{Record: &record}, service.now().UTC())
	if err != nil {
		return 0, err
	}
	return service.commit(state, expectedVersion, actor, action)
}

func (state *snapshot) normalizeCopyPreference(templateID string, fields []string) ([]string, error) {
	template, ok := lookupTemplate(templateID, state.CustomTypes)
	if !ok || templateID == "custom" {
		return nil, ErrInvalid
	}
	var keys []string
	for _, key := range fields {
		if !slices.ContainsFunc(template.Fields, func(f FieldSpec) bool { return f.Key == key }) {
			return nil, ErrInvalid
		}
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// SetCopyPreference saves ordered field keys. An empty selection restores the template default.
func (service *Service) SetCopyPreference(actor Actor, expectedVersion uint64, templateID string, fields []string) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	keys, err := state.normalizeCopyPreference(templateID, fields)
	if err != nil {
		return 0, err
	}
	if len(keys) == 0 {
		delete(state.CopyPreferences, templateID)
	} else {
		if state.CopyPreferences == nil {
			state.CopyPreferences = make(map[string][]string)
		}
		state.CopyPreferences[templateID] = keys
	}
	return service.commit(state, expectedVersion, actor, "save_copy_preference")
}

func (service *Service) SetSensitivity(actor Actor, expectedVersion uint64, change SensitivityChange) (uint64, error) {
	if actor != ActorOwnerUI {
		return 0, ErrForbidden
	}
	state, err := service.loadAt(expectedVersion)
	if err != nil {
		return 0, err
	}
	record, err := state.Records[change.RecordID].withSensitivity(state.CustomTypes, actor, change)
	if err != nil {
		return 0, err
	}
	record.UpdatedAt = service.now().UTC()
	state.Records[record.ID] = record
	if err := state.validate(); err != nil {
		return 0, err
	}
	return service.commit(state, expectedVersion, actor, "set_sensitivity")
}

func (service *Service) Project(selection Selection, view View) (Projection, error) {
	state, _, err := service.load()
	if err != nil {
		return Projection{}, err
	}
	fields, err := selection.resolve(state)
	if err != nil {
		return Projection{}, err
	}
	result, err := project(fields, view)
	if err != nil {
		return Projection{}, err
	}
	result.RecordID, result.ProfileID = selection.RecordID, selection.ProfileID
	return result, nil
}

// OneTimeRevealInfo pairs a chat one-time reveal projection with the masked
// record metadata resolved from the exact same vault snapshot.
type OneTimeRevealInfo struct {
	Projection  Projection
	Record      RecordInfo
	CustomTypes []CustomType
}

// DescribeOneTimeReveal validates a single-record chat one-time reveal and
// projects both the reveal result and masked record metadata from one snapshot.
func (service *Service) DescribeOneTimeReveal(selection Selection) (OneTimeRevealInfo, error) {
	if selection.RecordID == "" || selection.ProfileID != "" {
		return OneTimeRevealInfo{}, ErrInvalid
	}
	state, _, err := service.load()
	if err != nil {
		return OneTimeRevealInfo{}, err
	}
	fields, err := selection.resolve(state)
	if err != nil {
		return OneTimeRevealInfo{}, err
	}
	proj, err := project(fields, View{Channel: ChannelChat, OneTimeReveal: true})
	if err != nil {
		return OneTimeRevealInfo{}, err
	}
	proj.RecordID = selection.RecordID
	record, ok := state.Records[selection.RecordID]
	if !ok {
		return OneTimeRevealInfo{}, ErrInvalid
	}
	recInfo, err := buildRecordInfo(record, state.CustomTypes, state.Subjects[record.SubjectID].Title, false)
	if err != nil {
		return OneTimeRevealInfo{}, err
	}
	customTypes := slices.SortedFunc(maps.Values(state.CustomTypes), func(a, b CustomType) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return OneTimeRevealInfo{
		Projection:  proj,
		Record:      recInfo,
		CustomTypes: customTypes,
	}, nil
}

const maxPlaintextRequests = 1024

// OneTimeReveal holds an uncommitted one-time chat reveal bound to requestID.
// Callers must invoke Commit after final session/delivery checks succeed, or
// Abort to release the in-flight reservation without consuming requestID.
type OneTimeReveal struct {
	Projection Projection
	ledger     *RequestLedger
	requestID  string
	done       chan struct{}
	once       sync.Once
}

// BeginOneTimeReveal resolves a single-record chat one-time reveal and reserves
// requestID in flight so concurrent callers with the same ID serialize on the
// final outcome. Rejected requests do not consume requestID.
func (service *Service) BeginOneTimeReveal(selection Selection, requestID string) (*OneTimeReveal, error) {
	if strings.TrimSpace(requestID) == "" || selection.RecordID == "" || selection.ProfileID != "" {
		return nil, ErrInvalid
	}
	done, err := service.ledger.reservePlaintext(requestID)
	if err != nil {
		return nil, err
	}
	proj, err := service.Project(selection, View{Channel: ChannelChat, OneTimeReveal: true})
	if err != nil {
		service.ledger.abortPlaintext(requestID, done)
		return nil, err
	}
	return &OneTimeReveal{
		Projection: proj,
		ledger:     service.ledger,
		requestID:  requestID,
		done:       done,
	}, nil
}

// Commit marks the reserved requestID as consumed so subsequent replays fail
// with ErrReplay. Calling Commit or Abort more than once is a no-op.
func (reveal *OneTimeReveal) Commit() {
	if reveal == nil || reveal.ledger == nil {
		return
	}
	reveal.once.Do(func() {
		reveal.ledger.commitPlaintext(reveal.requestID, reveal.done)
	})
}

// Abort releases the in-flight reservation without consuming requestID so a
// caller whose final session validation failed does not burn the approval.
func (reveal *OneTimeReveal) Abort() {
	if reveal == nil || reveal.ledger == nil {
		return
	}
	reveal.once.Do(func() {
		reveal.ledger.abortPlaintext(reveal.requestID, reveal.done)
	})
}

// ProjectOneTime executes an owner-approved one-time chat reveal and binds
// requestID so the same approval cannot be replayed concurrently or later.
// Rejected requests do not consume requestID.
func (service *Service) ProjectOneTime(selection Selection, requestID string) (Projection, error) {
	reveal, err := service.BeginOneTimeReveal(selection, requestID)
	if err != nil {
		return Projection{}, err
	}
	reveal.Commit()
	return reveal.Projection, nil
}
