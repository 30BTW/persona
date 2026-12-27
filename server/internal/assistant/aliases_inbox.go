package assistant

import "github.com/nwverse/persona/server/internal/assistant/inbox/record"

// The Inbox's item record is package record's. The root's flows and the packages that name it through assistant keep
// these names; this file only shrinks (docs/plans/plan-inbox-vertical-slice.md, D4).

//go:fix inline
type InboxAgent = record.InboxAgent

//go:fix inline
type InboxChainEntry = record.InboxChainEntry

//go:fix inline
type InboxChainLink = record.InboxChainLink

//go:fix inline
type InboxItem = record.InboxItem

//go:fix inline
type InboxMail = record.InboxMail

//go:fix inline
type InboxParent = record.InboxParent

//go:fix inline
type InboxRelated = record.InboxRelated

//go:fix inline
type InboxReplyPolicySnapshot = record.InboxReplyPolicySnapshot

//go:fix inline
type InboxSuggestion = record.InboxSuggestion

//go:fix inline
type InboxSuggestionAttempt = record.InboxSuggestionAttempt

//go:fix inline
type InboxTodoForward = record.InboxTodoForward

//go:fix inline
type MuteOption = record.MuteOption

//go:fix inline
type inboxAutoAgentNotify = record.InboxAutoAgentNotify

//go:fix inline
type inboxMailTarget = record.InboxMailTarget

//go:fix inline
type inboxNote = record.InboxNote

//go:fix inline
type inboxReplyApproval = record.InboxReplyApproval

//go:fix inline
type inboxTaskEventMark = record.InboxTaskEventMark

const (
	//go:fix inline
	AgentDrafted = record.AgentDrafted
	//go:fix inline
	AgentQueued = record.AgentQueued
	//go:fix inline
	AgentRunning = record.AgentRunning
	//go:fix inline
	AgentSkipped = record.AgentSkipped
	//go:fix inline
	ChainConcluded = record.ChainConcluded
	//go:fix inline
	ChainDone = record.ChainDone
	//go:fix inline
	ChainReceived = record.ChainReceived
	//go:fix inline
	ChainSelfReplied = record.ChainSelfReplied
	//go:fix inline
	ChainTriaged = record.ChainTriaged
	//go:fix inline
	FolderByModel = record.FolderByModel
	//go:fix inline
	HandlingAgent = record.HandlingAgent
	//go:fix inline
	HandlingDone = record.HandlingDone
	//go:fix inline
	HandlingLooking = record.HandlingLooking
	//go:fix inline
	HandlingOwner = record.HandlingOwner
	//go:fix inline
	HandlingWaiting = record.HandlingWaiting
	//go:fix inline
	KindMail = record.KindMail
	//go:fix inline
	LinkSource = record.LinkSource
	//go:fix inline
	NowFolded = record.NowFolded
	//go:fix inline
	ParentTodo = record.ParentTodo
	//go:fix inline
	StatusNoise = record.StatusNoise
	//go:fix inline
	SuggestReply = record.SuggestReply
	//go:fix inline
	TierAction = record.TierAction
	//go:fix inline
	TierFYI = record.TierFYI
	//go:fix inline
	ViaAssistant = record.ViaAssistant
	//go:fix inline
	mergeCtxMax = record.MergeCtxMax
	//go:fix inline
	suggestionSending = record.SuggestionSending
	//go:fix inline
	suggestionUnknown = record.SuggestionUnknown
)
