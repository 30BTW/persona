package taskcaps

import (
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// What kind of device a phone-tool provider is. The hub's books know it by the OS name a client says in its hello, the
// apps' list keeps and the kind a device registers for pushes; these rules read them, and the hub holds the locks.

// IsIPadOSName reports whether osName identifies an iPadOS client.
func IsIPadOSName(osName string) bool { return isOS(osName, "ipados") }

// IsIOSPhoneOSName reports whether osName identifies an iOS (iPhone) client.
func IsIOSPhoneOSName(osName string) bool { return isOS(osName, "ios") }

// IsAndroidOSName reports whether osName identifies an Android client.
func IsAndroidOSName(osName string) bool { return isOS(osName, "android") }

func isOS(osName, name string) bool {
	s := strings.ToLower(strings.TrimSpace(osName))
	return s == name || strings.HasPrefix(s, name+" ")
}

// AppsOS is the OS name each credential's app last reported, without the apps that named none.
func AppsOS(apps map[string]assistantwire.ClientApp) map[string]string {
	out := map[string]string{}
	for credential, app := range apps {
		if osName := strings.TrimSpace(app.OS); osName != "" {
			out[credential] = osName
		}
	}
	return out
}

// PushIPads is the device ids and credentials of the devices that registered for pushes as an iPad.
func PushIPads(devices map[string]db.Device) map[string]bool {
	out := map[string]bool{}
	for _, d := range devices {
		if !strings.EqualFold(strings.TrimSpace(d.Kind), "ipad") {
			continue
		}
		for _, id := range []string{d.DeviceID, d.CredentialID} {
			if id != "" {
				out[id] = true
			}
		}
	}
	return out
}

// DeviceOS is the best known OS name of a device: what it said itself, else what its credential's last hello said,
// else what the apps' list keeps for the credential.
func DeviceOS(said, credential string, hellos, apps map[string]string) string {
	if said != "" || credential == "" {
		return said
	}
	if osName := hellos[credential]; osName != "" {
		return osName
	}
	return apps[credential]
}

// IsIPad reports whether a device is an iPad, by its OS name or because one of its ids registered for pushes as one.
func IsIPad(osName string, pushIPads map[string]bool, ids ...string) bool {
	if IsIPadOSName(osName) {
		return true
	}
	for _, id := range ids {
		if pushIPads[id] {
			return true
		}
	}
	return false
}

// KnowsPhone reports whether osNames has a credential of an iPhone or an Android phone that is not revoked.
func KnowsPhone(osNames map[string]string, revoked func(credential string) bool) bool {
	for credential, osName := range osNames {
		if (IsIOSPhoneOSName(osName) || IsAndroidOSName(osName)) && !revoked(credential) {
			return true
		}
	}
	return false
}

// DropReplacedRegistrations forgets the registrations a device's newer one replaces: the same credential under
// another device id. A reinstall keeps the credential (the keychain) but starts a new push id (UserDefaults), so the
// old id's tools stayed listed for the model and drew its wakes, though no app offered them any more: a phone_* call
// then answered that the iPhone was not connected while it was (ReplacePhoneTools deletes the same rows).
func DropReplacedRegistrations(registrations map[string]db.PhoneToolRegistration, newer db.PhoneToolRegistration) {
	if newer.CredentialID == "" {
		return
	}
	for id, r := range registrations {
		if id != newer.DeviceID && r.CredentialID == newer.CredentialID {
			delete(registrations, id)
		}
	}
}

// PhoneToolList combines stored registrations in device order, keeping the most
// detailed definition for each tool allowed by the device and module policy.
func PhoneToolList(registrations map[string]db.PhoneToolRegistration, access ModuleState, isPad func(db.PhoneToolRegistration) bool) []proto.Tool {
	ids := make([]string, 0, len(registrations))
	for id := range registrations {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tools := []proto.Tool{}
	byName := map[string]int{}
	for _, id := range ids {
		reg := registrations[id]
		isIPad := isPad(reg)
		for _, tool := range reg.Tools {
			if policy, declared := PhoneToolPolicyFor(tool.Name); declared {
				if isIPad && policy.SkipIPad() || !access.Allowed(policy) {
					continue
				}
			}
			if i, ok := byName[tool.Name]; ok {
				if len([]rune(tool.Description)) > len([]rune(tools[i].Description)) ||
					(tool.Description == tools[i].Description && len(tool.InputSchema) > len(tools[i].InputSchema)) {
					tools[i] = tool
				}
			} else {
				byName[tool.Name] = len(tools)
				tools = append(tools, tool)
			}
		}
	}
	return tools
}
