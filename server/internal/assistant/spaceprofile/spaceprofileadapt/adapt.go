package spaceprofileadapt

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

const supervisorKey = "supervisor"

var errSupervisor = errors.New(`supervisor: a conversation id ("" for none), without spaces`)

// Record is one space profile's configuration data as plain text fields.
type Record struct {
	Slug        string
	DirName     string
	Supervision string
	WorkDirRoot string
	Supervisor  string
}

// Catalog accumulates state directory names, an optional custom data directory, and registered space profiles before
// judging an agent working directory through spaceprofile.JudgeAgentWorkdir. The zero Catalog holds nothing.
type Catalog struct {
	dataDir   opt.Option[spaceprofile.DirPath]
	stateDirs []spaceprofile.StateDirName
	profiles  []spaceprofile.Profile
}

// AddStateDir records a recognized Persona state directory name (such as ".persona"); invalid names are ignored.
func (c *Catalog) AddStateDir(name string) {
	if parsed, f := outcome.Unpack(spaceprofile.ParseStateDirName(name)); f == nil {
		c.stateDirs = append(c.stateDirs, parsed)
	}
}

// SetDataDir records a computer's custom state data directory (POSIX-normalized); empty text clears it.
func (c *Catalog) SetDataDir(dir string) {
	if strings.TrimSpace(dir) == "" {
		c.dataDir = opt.None[spaceprofile.DirPath]()
		return
	}
	if parsed, f := outcome.Unpack(spaceprofile.ParseDirPath(dir)); f == nil {
		c.dataDir = opt.Some(parsed)
	}
}

// Add records one registered space profile; entries with invalid slug, dir, or workdir_root are ignored.
func (c *Catalog) Add(r Record) {
	slug, sf := outcome.Unpack(spaceprofile.ParseSlug(r.Slug))
	dir, df := outcome.Unpack(spaceprofile.ParseRelDir(r.DirName))
	root, rf := outcome.Unpack(spaceprofile.ParseWorkdirRoot(r.WorkDirRoot))
	if sf != nil || df != nil || rf != nil || slug.IsMain() {
		return
	}
	supOpt, supFail := outcome.Unpack(spaceprofile.ParseSupervisionOption(r.Supervision))
	if supFail != nil {
		supOpt = spaceprofile.SupervisionOptionNone()
	}
	supID, idFail := outcome.Unpack(spaceprofile.ParseSupervisorID(r.Supervisor))
	if idFail != nil {
		supID = spaceprofile.SupervisorIDNone()
	}
	sup := spaceprofile.ResolveSupervisor(supOpt, supID)
	c.profiles = append(c.profiles, spaceprofile.NewProfile(slug, dir, root, sup))
}

// JudgeWorkdir judges whether POSIX-normalized cwd may host an agent under the accumulated host layout.
// Empty cwd returns WorkdirVerdictAllow (required-directory checks run separately).
func (c *Catalog) JudgeWorkdir(cwd string) spaceprofile.WorkdirVerdict {
	if strings.TrimSpace(cwd) == "" {
		return spaceprofile.WorkdirVerdictAllow()
	}
	dir, f := outcome.Unpack(spaceprofile.ParseDirPath(cwd))
	if f != nil {
		return spaceprofile.WorkdirVerdictAllow()
	}
	layout := spaceprofile.NewHostLayout(c.dataDir, c.stateDirs, c.profiles)
	return spaceprofile.JudgeAgentWorkdir(dir, layout)
}

// CheckSupervisorJSON validates the raw JSON value of a track config_override's "supervisor" field: a JSON string that
// is empty (none) or a conversation id of at most 200 bytes without whitespace.
func CheckSupervisorJSON(raw string) error {
	_, err := parseSupervisorJSON(raw)
	return err
}

// ReadSupervision resolves the effective supervisor conversation for a space whose kind has supervision option
// supervision and whose track config_override JSON is overrideJSON. Record.Supervisor is "" when supervision is "none",
// the override names none, or the override cannot be read.
func ReadSupervision(supervision, overrideJSON string) Record {
	supOpt, supFail := outcome.Unpack(spaceprofile.ParseSupervisionOption(supervision))
	if supFail != nil || supOpt.IsNone() || strings.TrimSpace(overrideJSON) == "" {
		return Record{Supervision: supervision}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(overrideJSON), &fields) != nil {
		return Record{Supervision: supervision}
	}
	raw, ok := fields[supervisorKey]
	if !ok {
		return Record{Supervision: supervision}
	}
	id, err := parseSupervisorJSON(string(raw))
	if err != nil {
		return Record{Supervision: supervision}
	}
	return Record{
		Supervision: supervision,
		Supervisor:  spaceprofile.ResolveSupervisor(supOpt, id).Wire(),
	}
}

func parseSupervisorJSON(raw string) (spaceprofile.SupervisorID, error) {
	var id string
	if err := json.NewDecoder(strings.NewReader(raw)).Decode(&id); err != nil {
		return spaceprofile.SupervisorIDNone(), errSupervisor
	}
	parsed, f := outcome.Unpack(spaceprofile.ParseSupervisorID(id))
	if f != nil {
		return spaceprofile.SupervisorIDNone(), errSupervisor
	}
	return parsed, nil
}

// CheckWorkdirRoot validates a configured workdir_root value (empty is valid and means the default "work").
func CheckWorkdirRoot(raw string) error {
	if _, f := outcome.Unpack(spaceprofile.ParseWorkdirRoot(raw)); f != nil {
		return errors.New("workdir_root: must be a clean relative subdirectory path (e.g. \"work\")")
	}
	return nil
}

// SlugOf parses raw as a space slug ("" for main).
func SlugOf(raw string) outcome.Of[spaceprofile.Slug, fail.Fail] {
	return outcome.Widen(spaceprofile.ParseSlug(raw))
}

// DefaultScope returns the default own-space list scope for space (falling back to main on invalid input).
func DefaultScope(space string) spaceprofile.ListScope {
	slug, f := outcome.Unpack(spaceprofile.ParseSlug(space))
	if f != nil {
		slug = spaceprofile.SlugMain()
	}
	return spaceprofile.DefaultListScope(slug)
}

// ResolveListScope resolves a list tool's scope and optional explicit space filter for callerSpace.
func ResolveListScope(callerSpace, rawScope string, hasExplicitSpace bool, explicitSpace string) outcome.Of[spaceprofile.ListScope, fail.Fail] {
	return outcome.Then(spaceprofile.ParseSlug(callerSpace), func(caller spaceprofile.Slug) outcome.Of[spaceprofile.ListScope, spaceprofile.Fail] {
		return outcome.Map(spaceprofile.ParseScopeRequest(rawScope, hasExplicitSpace, explicitSpace), func(req spaceprofile.ScopeRequest) spaceprofile.ListScope {
			return spaceprofile.ResolveListScope(caller, req)
		})
	})
}

// ResolveListScopeJSON parses optional {"scope", "space"} fields from a list tool's JSON arguments for callerSpace.
func ResolveListScopeJSON(callerSpace, rawJSON string) outcome.Of[spaceprofile.ListScope, fail.Fail] {
	var in struct {
		Scope string  `json:"scope"`
		Space *string `json:"space"`
	}
	_ = json.Unmarshal([]byte(rawJSON), &in)
	hasSpace, sp := false, ""
	if in.Space != nil {
		hasSpace, sp = true, *in.Space
	}
	return ResolveListScope(callerSpace, in.Scope, hasSpace, sp)
}
