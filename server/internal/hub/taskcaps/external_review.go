package taskcaps

import "slices"

const externalReviewModuleFeature = "module.external-review"

// ExternalReviewModuleAllowed reports whether a live manager explicitly enables external review shares.
// Strictly requires a live connected manager announcing both "modules" and "module.external-review"; returns false
// before handshake, during disconnect/restart/switch, and on older managers without "modules".
func ExternalReviewModuleAllowed(connected bool, managerFeatures, effectiveModuleFeatures []string) bool {
	if !connected || !slices.Contains(managerFeatures, modulesMarker) {
		return false
	}
	return slices.Contains(effectiveModuleFeatures, externalReviewModuleFeature)
}
