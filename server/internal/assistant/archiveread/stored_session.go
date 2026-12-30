package archiveread

import (
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// StoredSession is the cold source for the bounded row cache. The archive
// setting is a single document. Its published snapshot must remain readable
// while the store is busy, including aliases and close fences.
type StoredSession = storedSession

type storedSession struct {
	MachineID        string
	SessionID        string
	Title            string
	Cwd              string
	WorkspaceCwd     string
	RepoRoot         string
	Worktree         string
	Branch           string
	Space            string
	Agent            string
	AgentLabel       string
	AgentName        string
	SourceKind       string
	SourceThreadID   string
	SourceInstanceID string
	ParentThreadID   string
	ParentSessionID  string
	RootSessionID    string
	LastText         string
	ReadOnlyReason   string
	Status           string
	State            string
	IsSubagent       bool
	UpdatedAt        time.Time
	Capabilities     *proto.SessionCapabilities
	Hierarchy        *proto.SessionHierarchy
	extra            *proto.Session
}

func takeField[T any](src *T) T {
	value := *src
	var zero T
	*src = zero
	return value
}

// KeepSession retains just the fields of Snapshot for ordinary records.
// Preserve uncommon legacy fields losslessly when a row has any.
func KeepSession(s proto.Session) storedSession {
	kept := storedSession{
		MachineID:        takeField(&s.MachineID),
		SessionID:        takeField(&s.SessionID),
		Title:            takeField(&s.Title),
		Cwd:              takeField(&s.Cwd),
		WorkspaceCwd:     takeField(&s.WorkspaceCwd),
		RepoRoot:         takeField(&s.RepoRoot),
		Worktree:         takeField(&s.Worktree),
		Branch:           takeField(&s.Branch),
		Space:            takeField(&s.Space),
		Agent:            takeField(&s.Agent),
		AgentLabel:       takeField(&s.AgentLabel),
		AgentName:        takeField(&s.AgentName),
		SourceKind:       takeField(&s.SourceKind),
		SourceThreadID:   takeField(&s.SourceThreadID),
		SourceInstanceID: takeField(&s.SourceInstanceID),
		ParentThreadID:   takeField(&s.ParentThreadID),
		ParentSessionID:  takeField(&s.ParentSessionID),
		RootSessionID:    takeField(&s.RootSessionID),
		LastText:         takeField(&s.LastText),
		ReadOnlyReason:   takeField(&s.ReadOnlyReason),
		Status:           takeField(&s.Status),
		State:            takeField(&s.State),
		IsSubagent:       takeField(&s.IsSubagent),
		UpdatedAt:        takeField(&s.UpdatedAt),
		Capabilities:     takeField(&s.Capabilities),
		Hierarchy:        takeField(&s.Hierarchy),
	}
	if !reflect.ValueOf(&s).Elem().IsZero() {
		kept.extra = new(s)
	}
	return kept
}

func (v storedSession) Expand() (s proto.Session) {
	if v.extra != nil {
		s = *v.extra
	}
	s.MachineID = v.MachineID
	s.SessionID = v.SessionID
	s.Title = v.Title
	s.Cwd = v.Cwd
	s.WorkspaceCwd = v.WorkspaceCwd
	s.RepoRoot = v.RepoRoot
	s.Worktree = v.Worktree
	s.Branch = v.Branch
	s.Space = v.Space
	s.Agent = v.Agent
	s.AgentLabel = v.AgentLabel
	s.AgentName = v.AgentName
	s.SourceKind = v.SourceKind
	s.SourceThreadID = v.SourceThreadID
	s.SourceInstanceID = v.SourceInstanceID
	s.ParentThreadID = v.ParentThreadID
	s.ParentSessionID = v.ParentSessionID
	s.RootSessionID = v.RootSessionID
	s.LastText = v.LastText
	s.ReadOnlyReason = v.ReadOnlyReason
	s.Status = v.Status
	s.State = v.State
	s.IsSubagent = v.IsSubagent
	s.UpdatedAt = v.UpdatedAt
	s.Capabilities = v.Capabilities
	s.Hierarchy = v.Hierarchy
	return s
}

func (v storedSession) MarshalJSON() ([]byte, error) { return v.Expand().MarshalJSON() }

func (v *storedSession) UnmarshalJSON(data []byte) error {
	s := v.Expand()
	if err := s.UnmarshalJSON(data); err != nil {
		return err
	}
	*v = KeepSession(s)
	return nil
}
