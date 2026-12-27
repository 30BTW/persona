package taskcaps

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	modulesMarker       = "modules"
	healthModuleFeature = "module.health"
)

// IsPhoneHealthTool reports whether name is a phone health or workout tool governed by the Health module.
func IsPhoneHealthTool(name string) bool {
	return strings.HasPrefix(name, "phone_health_") ||
		strings.HasPrefix(name, "phone_workouts_") ||
		strings.HasPrefix(name, "phone_workout_")
}

// IsIPadOSName reports whether osName identifies an iPadOS client.
func IsIPadOSName(osName string) bool {
	s := strings.ToLower(strings.TrimSpace(osName))
	return s == "ipados" || strings.HasPrefix(s, "ipados ")
}

// IsIOSPhoneOSName reports whether osName identifies an iOS (iPhone) client.
func IsIOSPhoneOSName(osName string) bool {
	s := strings.ToLower(strings.TrimSpace(osName))
	return s == "ios" || strings.HasPrefix(s, "ios ")
}

// IsAndroidOSName reports whether osName identifies an Android client.
func IsAndroidOSName(osName string) bool {
	s := strings.ToLower(strings.TrimSpace(osName))
	return s == "android" || strings.HasPrefix(s, "android ")
}

// HealthModuleAllowed reports whether the live default manager says the owner's Health switch is on, claimed or not.
// An older manager does not name the capability; its module.health flag, which implies the switch, still counts. It is
// false before the handshake and while no manager is connected.
func HealthModuleAllowed(connected bool, capabilities, effectiveModuleFeatures []string) bool {
	return connected && (slices.Contains(capabilities, assistantwire.CapabilityPhoneHealth) ||
		slices.Contains(effectiveModuleFeatures, healthModuleFeature))
}
