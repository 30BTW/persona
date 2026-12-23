package updateprogram

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// switchBlockOrder keeps the hub's blocker order stable even when the machine
// roster order changes. It follows the §11 table's hub-layer rows.
var switchBlockOrder = [...]string{
	BusyConversationTurn, BusyConversationNeedsYou, BusyMachineRedeploying, BusyOther,
}

// SwitchBlocks groups busy rows into the hub layer's §11 blockers. Only a row
// with a session id becomes a conversation ref: a node-level refusal is a
// machine row and must not be reported as a conversation with an empty id.
func SwitchBlocks(items []BusyItem) []assistantwire.SwitchBlock {
	byCode := make(map[string]assistantwire.SwitchBlock, len(switchBlockOrder))
	for _, item := range items {
		code := item.Code
		switch code {
		case BusyConversationTurn, BusyConversationNeedsYou, BusyMachineRedeploying, BusyOther:
		default:
			code = BusyOther
		}
		block := byCode[code]
		block.Code = code
		block.Count++
		if item.SessionID != "" {
			block.Refs = append(block.Refs, assistantwire.SwitchRef{
				Kind: assistantwire.SwitchRefConversation,
				ID:   assistantwire.SwitchRefID(item.SessionID), Title: item.Title,
			})
		}
		byCode[code] = block
	}
	out := make([]assistantwire.SwitchBlock, 0, len(byCode))
	for _, code := range switchBlockOrder {
		if block, ok := byCode[code]; ok {
			out = append(out, block)
		}
	}
	return out
}

// MergeBusyItems appends gate-only blockers without repeating an item the ordinary
// restart projection already names. A machine row and a conversation row differ.
func MergeBusyItems(base, extra []BusyItem) []BusyItem {
	for _, item := range extra {
		duplicate := false
		for _, have := range base {
			if have.MachineID == item.MachineID && have.SessionID == item.SessionID &&
				(item.SessionID != "" || have.Code == item.Code) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			base = append(base, item)
		}
	}
	return base
}

// ProjectIdleRefusal projects the exact verifyIdleRoster refusal into gate-only
// busy rows. shown is the ordinary restart projection and sessionRows are the
// switch-blocking conversations found on the refusing device. The ordinary
// updateBusy list deliberately omits session-hosted work that a restart would
// not interrupt; the planned switch's native idle check still waits for it.
func ProjectIdleRefusal(err error, shown, sessionRows []BusyItem, deviceName string, lang i18n.Lang) []BusyItem {
	device, reason, ok := IdleRefusalParts(err)
	if !ok {
		return nil
	}
	switch reason {
	case BusyConversationTurn, BusyConversationNeedsYou, BusyMachineRedeploying:
		for _, b := range shown {
			if b.MachineID == device {
				return nil // the ordinary list already names this device's blocker
			}
		}
	}
	if reason == "session_busy_or_unknown" && len(sessionRows) > 0 {
		return sessionRows
	}
	code, titleKey := BusyOther, idleRefusalTextKey(reason)
	if reason == BusyMachineRedeploying {
		code, titleKey = BusyMachineRedeploying, "busy_redeploying"
	}
	return []BusyItem{{MachineID: device, Machine: deviceName, Title: updateText(lang, titleKey), Code: code}}
}

// idleRefusalTextKey keeps node-level refusals understandable without exposing
// their stable wire reason in the UI.
func idleRefusalTextKey(reason string) string {
	switch reason {
	case "device_offline", "connection_unavailable":
		return "busy_idle_offline"
	case "native_idle_rpc_failed", "idle_check_timed_out":
		return "busy_idle_no_response"
	case "native_idle_unsupported":
		return "busy_idle_update_node"
	case "missing_from_device_roster", "device_roster_unavailable", "device_roster_changed":
		return "busy_idle_roster"
	case "duplicate_node_identity":
		return "busy_idle_duplicate"
	default:
		return "busy_idle_unconfirmed"
	}
}
