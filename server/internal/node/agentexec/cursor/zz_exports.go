package cursor

// Transitional exports retained for active callers outside agentexec/cursor.
// Dead and internal-only E* exports have been retired (Refs #41307, #33387).

type ECursorACPMeta = cursorACPMeta
type EAcpRPCMessage = acpRPCMessage

var ECursorUUID = cursorUUID
var ECursorACPPermissionModes = cursorACPPermissionModes
var EErrCursorACPUnavailable = errCursorACPUnavailable
var EErrCursorACPAuthRequired = errCursorACPAuthRequired

const ECursorIDPrefix = cursorIDPrefix
const ECursorACPSessionsDir = cursorACPSessionsDir
const ECursorACPRuntimeID = cursorACPRuntimeID
const ECursorApprovalPrefix = cursorApprovalPrefix
const ECursorHooksOffFile = cursorHooksOffFile

var EIsCursorSessionID = isCursorSessionID
var ECursorNativeID = cursorNativeID
var ECursorACPSessionsRoot = cursorACPSessionsRoot
var ECursorACPUUIDFromID = cursorACPUUIDFromID
var ESetCursorACPExternalOpen = setCursorACPExternalOpen
var ECursorACPAlwaysKeys = cursorACPAlwaysKeys
var EAcquireCursorACPSessionLock = acquireCursorACPSessionLock
var EStartCursorACPProc = startCursorACPProc
var ECursorHookCommand = cursorHookCommand
var EIsCursorPersonaEntry = isCursorPersonaEntry
var ECursorHookBin = cursorHookBin
var ECursorHooksWanted = cursorHooksWanted
var ECursorHooksState = cursorHooksState
