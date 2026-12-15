package persona.core.domain.artifacts

import persona.core.contracts.ARTIFACT_EXPIRY_CHOICES
import persona.core.contracts.ARTIFACT_EXPIRY_KEEP_CURRENT
import persona.core.contracts.Artifact
import persona.core.contracts.ArtifactNetworkLevel
import persona.core.contracts.ArtifactStatus
import persona.core.contracts.ArtifactsApiException
import persona.core.contracts.api.HubCodedFailure
import java.text.Normalizer
import java.util.Locale

/** Effective display status of a published page, matching Web `PublishedPages.tsx`. */
enum class ArtifactEffectiveStatus {
    Active,
    Expired,
    Revoked,
    ForcedOffline,
    RevokedByAssistant,
}

/** Status filter tabs on the Published Pages management screen. */
enum class ArtifactFilter {
    All,
    Active,
    Expired,
    Revoked,
}

/** Counts across each status filter bucket. */
data class ArtifactStatusCounts(
    val all: Int = 0,
    val active: Int = 0,
    val expired: Int = 0,
    val revoked: Int = 0,
)

/** Computes effective status for display and filtering. */
fun effectiveStatusOf(artifact: Artifact): ArtifactEffectiveStatus {
    if (artifact.status == ArtifactStatus.Revoked) {
        return when (artifact.revokedByKind?.lowercase(Locale.ROOT)) {
            "admin" -> ArtifactEffectiveStatus.ForcedOffline
            "assistant" -> ArtifactEffectiveStatus.RevokedByAssistant
            else -> ArtifactEffectiveStatus.Revoked
        }
    }
    if (artifact.expired) return ArtifactEffectiveStatus.Expired
    return ArtifactEffectiveStatus.Active
}

/** Whether [artifact] is currently online (neither revoked nor expired). */
fun Artifact.isOnline(): Boolean = effectiveStatusOf(this) == ArtifactEffectiveStatus.Active

/** Counts artifacts across All / Active / Expired / Revoked buckets. */
fun countArtifactsByStatus(artifacts: List<Artifact>): ArtifactStatusCounts {
    var active = 0
    var expired = 0
    var revoked = 0
    for (artifact in artifacts) {
        when (effectiveStatusOf(artifact)) {
            ArtifactEffectiveStatus.Active -> active++
            ArtifactEffectiveStatus.Expired -> expired++
            ArtifactEffectiveStatus.Revoked,
            ArtifactEffectiveStatus.ForcedOffline,
            ArtifactEffectiveStatus.RevokedByAssistant -> revoked++
        }
    }
    return ArtifactStatusCounts(
        all = artifacts.size,
        active = active,
        expired = expired,
        revoked = revoked,
    )
}

/** Filters published pages by status bucket and whitespace-separated NFKC query terms. */
fun filterArtifacts(
    artifacts: List<Artifact>,
    filter: ArtifactFilter,
    query: String,
): List<Artifact> {
    val terms = normalizeSearchText(query).split(Regex("\\s+")).filter(String::isNotEmpty)
    return artifacts.filter { artifact ->
        val status = effectiveStatusOf(artifact)
        val matchesStatus = when (filter) {
            ArtifactFilter.All -> true
            ArtifactFilter.Active -> status == ArtifactEffectiveStatus.Active
            ArtifactFilter.Expired -> status == ArtifactEffectiveStatus.Expired
            ArtifactFilter.Revoked -> status == ArtifactEffectiveStatus.Revoked ||
                status == ArtifactEffectiveStatus.ForcedOffline ||
                status == ArtifactEffectiveStatus.RevokedByAssistant
        }
        if (!matchesStatus) return@filter false
        if (terms.isEmpty()) return@filter true
        val haystack = normalizeSearchText(
            listOfNotNull(
                artifact.title,
                artifact.summary,
                artifact.sourceSessionTitle,
                artifact.sourceMachineName,
                artifact.sourceTodoTitle,
                artifact.artifactId,
            ).joinToString("\n"),
        )
        terms.all { it in haystack }
    }
}

private fun normalizeSearchText(raw: String): String =
    Normalizer.normalize(raw.trim(), Normalizer.Form.NFKC).lowercase(Locale.ROOT)

/** Normalizes a lifetime selection in days to one of `{1, 7, 30, 0}`, defaulting to `7`. */
fun normalizeExpiryDays(days: Int?): Int =
    if (days != null && days in ARTIFACT_EXPIRY_CHOICES) days else 7

/**
 * Normalizes a draft's initial expiry selection:
 * returns `null` when [isUpdate] is true and the draft suggests keeping the current expiry (`-1` or unset).
 */
fun normalizeDraftExpiryChoice(suggestedDays: Int?, isUpdate: Boolean): Int? {
    if (isUpdate && (suggestedDays == null || suggestedDays == ARTIFACT_EXPIRY_KEEP_CURRENT)) return null
    return normalizeExpiryDays(suggestedDays)
}

/** Normalizes an optional wire network level to a concrete level (defaulting to [ArtifactNetworkLevel.Standard]). */
fun normalizeNetworkLevel(level: ArtifactNetworkLevel?): ArtifactNetworkLevel = when (level) {
    ArtifactNetworkLevel.Offline -> ArtifactNetworkLevel.Offline
    ArtifactNetworkLevel.Open -> ArtifactNetworkLevel.Open
    else -> ArtifactNetworkLevel.Standard
}

/** Human-readable byte size formatting matching Web `formatArtifactBytes`. */
fun formatArtifactBytes(bytes: Long): String {
    if (bytes <= 0L) return "0 B"
    if (bytes < 1024L) return "$bytes B"
    if (bytes < 1024L * 1024L) {
        val kb = bytes.toDouble() / 1024.0
        return if (bytes < 10L * 1024L) String.format(Locale.US, "%.1f KB", kb)
        else String.format(Locale.US, "%.0f KB", kb)
    }
    if (bytes < 1024L * 1024L * 1024L) {
        return String.format(Locale.US, "%.1f MB", bytes.toDouble() / (1024.0 * 1024.0))
    }
    return String.format(Locale.US, "%.2f GB", bytes.toDouble() / (1024.0 * 1024.0 * 1024.0))
}

/**
 * Determines the Hub upload `Content-Type` (`"text/html"` or `"application/zip"`) from a picked file's
 * display name and MIME type, or returns `null` if the file is neither `.html`/`.htm` nor `.zip`.
 */
fun inferUploadContentType(fileName: String?, mimeType: String?): String? {
    val lowerName = fileName?.trim()?.lowercase(Locale.ROOT).orEmpty()
    val lowerMime = mimeType?.trim()?.lowercase(Locale.ROOT)?.substringBefore(';').orEmpty()
    return when {
        lowerName.endsWith(".zip") ||
            lowerMime == "application/zip" ||
            lowerMime == "application/x-zip-compressed" -> "application/zip"
        lowerName.endsWith(".html") ||
            lowerName.endsWith(".htm") ||
            lowerMime == "text/html" -> "text/html"
        else -> null
    }
}

/** Derives a default page title from a picked filename (stripping `.html`/`.htm`/`.zip`). */
fun defaultTitleFromFileName(fileName: String?): String {
    val clean = fileName?.trim().orEmpty()
    if (clean.isEmpty()) return ""
    val stripped = clean.replace(Regex("\\.(html?|zip)$", RegexOption.IGNORE_CASE), "")
    return stripped.trim().take(200)
}

/** Returns `true` when [error] represents an older Hub lacking Web Publishing (`404` / `405`). */
fun isUnsupportedWebPublishingHub(error: Throwable): Boolean {
    if (error is ArtifactsApiException) return error.isUnavailableEndpoint
    if (error is HubCodedFailure) return error.status == 404 || error.status == 405
    return false
}
