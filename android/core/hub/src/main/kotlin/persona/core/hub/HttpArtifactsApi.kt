package persona.core.hub

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.Artifact
import persona.core.contracts.ArtifactConfig
import persona.core.contracts.ArtifactDraft
import persona.core.contracts.ArtifactDraftDeclineRequest
import persona.core.contracts.ArtifactDraftDetailResponse
import persona.core.contracts.ArtifactDraftJsonRequest
import persona.core.contracts.ArtifactDraftListResponse
import persona.core.contracts.ArtifactDraftPublishRequest
import persona.core.contracts.ArtifactDraftSingleResponse
import persona.core.contracts.ArtifactLinkResponse
import persona.core.contracts.ArtifactListResponse
import persona.core.contracts.ArtifactNetworkLevel
import persona.core.contracts.ArtifactOwnerSessionRequest
import persona.core.contracts.ArtifactOwnerSessionResponse
import persona.core.contracts.ArtifactPreviewTokenResponse
import persona.core.contracts.ArtifactRepublishRequest
import persona.core.contracts.ArtifactRestoreRequest
import persona.core.contracts.ArtifactRevokeRequest
import persona.core.contracts.ArtifactSingleResponse
import persona.core.contracts.ArtifactUpdateRequest
import persona.core.contracts.ArtifactVersion
import persona.core.contracts.ArtifactVersionsResponse
import persona.core.contracts.ArtifactsApiException
import persona.core.contracts.ErrorBody
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ArtifactsApi
import persona.core.contracts.api.RequestManager

private const val ARTIFACT_UPLOAD_TIMEOUT_SECONDS = 60L
private val ArtifactJsonMediaType = "application/json; charset=utf-8".toMediaType()

/**
 * Production HTTP transport for Hub Web Publishing (`/api/v1/artifacts*` and `/api/v1/artifact-drafts*`).
 *
 * Uses exact center-Hub routes (`server/internal/hub/artifacts_http.go`), never hard-codes a publishing
 * origin, and maps structured Hub error codes (such as `409 draft_changed` and `403 owner_enrollment_required`)
 * to [ArtifactsApiException] while preserving [HubError.PairingExpired] for auth recovery.
 */
class HttpArtifactsApi internal constructor(
    private val execute: suspend (
        path: String,
        method: String,
        body: RequestBody?,
        headers: Map<String, String>,
        readTimeoutSeconds: Long?,
    ) -> Response,
    private val isCurrent: () -> Boolean = { true },
) : ArtifactsApi {

    constructor(
        connection: OkHttpHubConnection,
        isCurrent: () -> Boolean = { true },
    ) : this(
        execute = { path, method, body, headers, readTimeoutSeconds ->
            connection.request(
                path = path,
                method = method,
                body = body,
                headers = headers,
                readTimeoutSeconds = readTimeoutSeconds,
            )
        },
        isCurrent = isCurrent,
    )

    override suspend fun getConfig(): ArtifactConfig {
        val raw = runArtifactsRequest(CONFIG_PATH, method = "GET")
        if (raw.isBlank()) return ArtifactConfig()
        return JsonCodec.decodeFromString(ArtifactConfig.serializer(), raw)
    }

    override suspend fun listArtifacts(): ArtifactListResponse {
        val raw = runArtifactsRequest(ARTIFACTS_PATH, method = "GET")
        if (raw.isBlank()) return ArtifactListResponse()
        return JsonCodec.decodeFromString(ArtifactListResponse.serializer(), raw)
    }

    override suspend fun getArtifactLink(id: String): ArtifactLinkResponse {
        val raw = runArtifactsRequest(artifactPath(id, "link"), method = "GET")
        if (raw.isBlank()) return ArtifactLinkResponse()
        return JsonCodec.decodeFromString(ArtifactLinkResponse.serializer(), raw)
    }

    override suspend fun mintPreviewToken(id: String): ArtifactPreviewTokenResponse {
        val raw = runArtifactsRequest(artifactPath(id, "preview-token"), method = "POST", body = emptyBody())
        if (raw.isBlank()) return ArtifactPreviewTokenResponse()
        return JsonCodec.decodeFromString(ArtifactPreviewTokenResponse.serializer(), raw)
    }

    override suspend fun updateArtifact(id: String, patch: ArtifactUpdateRequest): Artifact {
        val body = JsonCodec.encodeToString(ArtifactUpdateRequest.serializer(), patch)
            .toRequestBody(ArtifactJsonMediaType)
        val raw = runArtifactsRequest(artifactPath(id), method = "PATCH", body = body)
        return JsonCodec.decodeFromString(ArtifactSingleResponse.serializer(), raw).artifact
    }

    override suspend fun listVersions(id: String): List<ArtifactVersion> {
        val raw = runArtifactsRequest(artifactPath(id, "versions"), method = "GET")
        if (raw.isBlank()) return emptyList()
        return JsonCodec.decodeFromString(ArtifactVersionsResponse.serializer(), raw).versions
    }

    override suspend fun restoreVersion(id: String, version: Int, expectedRevision: Long): Artifact {
        val body = JsonCodec.encodeToString(
            ArtifactRestoreRequest.serializer(),
            ArtifactRestoreRequest(version = version, expectedRevision = expectedRevision),
        ).toRequestBody(ArtifactJsonMediaType)
        val raw = runArtifactsRequest(artifactPath(id, "restore"), method = "POST", body = body)
        return JsonCodec.decodeFromString(ArtifactSingleResponse.serializer(), raw).artifact
    }

    override suspend fun revokeArtifact(id: String, expectedRevision: Long): Artifact {
        val body = JsonCodec.encodeToString(
            ArtifactRevokeRequest.serializer(),
            ArtifactRevokeRequest(expectedRevision = expectedRevision),
        ).toRequestBody(ArtifactJsonMediaType)
        val path = buildPath(
            segments = listOf("api", "v1", "artifacts", id),
            query = mapOf("expected_revision" to expectedRevision.toString()),
        )
        val raw = runArtifactsRequest(path, method = "DELETE", body = body)
        return JsonCodec.decodeFromString(ArtifactSingleResponse.serializer(), raw).artifact
    }

    override suspend fun republishArtifact(id: String, expectedRevision: Long, expiresInDays: Int): Artifact {
        val body = JsonCodec.encodeToString(
            ArtifactRepublishRequest.serializer(),
            ArtifactRepublishRequest(expectedRevision = expectedRevision, expiresInDays = expiresInDays),
        ).toRequestBody(ArtifactJsonMediaType)
        val raw = runArtifactsRequest(artifactPath(id, "republish"), method = "POST", body = body)
        return JsonCodec.decodeFromString(ArtifactSingleResponse.serializer(), raw).artifact
    }

    override suspend fun listDrafts(): List<ArtifactDraft> {
        val raw = runArtifactsRequest(DRAFTS_PATH, method = "GET")
        if (raw.isBlank()) return emptyList()
        return JsonCodec.decodeFromString(ArtifactDraftListResponse.serializer(), raw).drafts
    }

    override suspend fun getDraft(draftId: String): ArtifactDraftDetailResponse {
        val raw = runArtifactsRequest(draftPath(draftId), method = "GET")
        return JsonCodec.decodeFromString(ArtifactDraftDetailResponse.serializer(), raw)
    }

    override suspend fun createDraftJson(request: ArtifactDraftJsonRequest): ArtifactDraftDetailResponse {
        val body = JsonCodec.encodeToString(ArtifactDraftJsonRequest.serializer(), request)
            .toRequestBody(ArtifactJsonMediaType)
        val raw = runArtifactsRequest(
            path = DRAFTS_PATH,
            method = "POST",
            body = body,
            readTimeoutSeconds = ARTIFACT_UPLOAD_TIMEOUT_SECONDS,
        )
        return JsonCodec.decodeFromString(ArtifactDraftDetailResponse.serializer(), raw)
    }

    override suspend fun createDraftUpload(
        bytes: ByteArray,
        contentType: String,
        title: String,
        summary: String?,
        networkLevel: ArtifactNetworkLevel?,
        allowDownloads: Boolean?,
        expiresInDays: Int?,
        targetArtifactId: String?,
        draftId: String?,
    ): ArtifactDraftDetailResponse {
        val query = linkedMapOf<String, String>()
        query["title"] = title
        draftId?.takeIf(String::isNotBlank)?.let { query["draft_id"] = it }
        summary?.let { query["summary"] = it }
        networkLevel?.takeIf { it != ArtifactNetworkLevel.Unknown }?.let { query["network"] = it.wire }
        allowDownloads?.let { query["allow_downloads"] = it.toString() }
        expiresInDays?.let { query["expires_in_days"] = it.toString() }
        targetArtifactId?.takeIf(String::isNotBlank)?.let { query["target_artifact_id"] = it }
        val path = buildPath(segments = listOf("api", "v1", "artifact-drafts"), query = query)
        val body = bytes.toRequestBody(contentType.toMediaType())
        val raw = runArtifactsRequest(
            path = path,
            method = "POST",
            body = body,
            readTimeoutSeconds = ARTIFACT_UPLOAD_TIMEOUT_SECONDS,
        )
        return JsonCodec.decodeFromString(ArtifactDraftDetailResponse.serializer(), raw)
    }

    override suspend fun publishDraft(draftId: String, request: ArtifactDraftPublishRequest): Artifact {
        val body = JsonCodec.encodeToString(
            ArtifactDraftPublishRequest.serializer(),
            request.copy(confirmed = true),
        ).toRequestBody(ArtifactJsonMediaType)
        val raw = runArtifactsRequest(draftPath(draftId, "publish"), method = "POST", body = body)
        return JsonCodec.decodeFromString(ArtifactSingleResponse.serializer(), raw).artifact
    }

    override suspend fun declineDraft(draftId: String, expectedRevision: Long): ArtifactDraft {
        val body = JsonCodec.encodeToString(
            ArtifactDraftDeclineRequest.serializer(),
            ArtifactDraftDeclineRequest(expectedRevision = expectedRevision),
        ).toRequestBody(ArtifactJsonMediaType)
        val raw = runArtifactsRequest(draftPath(draftId, "decline"), method = "POST", body = body)
        return JsonCodec.decodeFromString(ArtifactDraftSingleResponse.serializer(), raw).draft
    }

    override suspend fun mintOwnerSession(artifactId: String): ArtifactOwnerSessionResponse {
        val body = JsonCodec.encodeToString(
            ArtifactOwnerSessionRequest.serializer(),
            ArtifactOwnerSessionRequest(artifactId = artifactId),
        ).toRequestBody(ArtifactJsonMediaType)
        val raw = runArtifactsRequest(OWNER_SESSION_PATH, method = "POST", body = body)
        return JsonCodec.decodeFromString(ArtifactOwnerSessionResponse.serializer(), raw)
    }

    private suspend fun runArtifactsRequest(
        path: String,
        method: String,
        body: RequestBody? = null,
        headers: Map<String, String> = emptyMap(),
        readTimeoutSeconds: Long? = null,
    ): String = withContext(RequestManager("")) {
        checkCurrent()
        try {
            execute(path, method, body, headers, readTimeoutSeconds).use { response ->
                checkCurrent()
                if (!response.isSuccessful) throw HubFailure.from(response)
                response.body?.string().orEmpty()
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: HubFailure) {
            throw toArtifactsFailure(failure)
        }
    }

    private fun toArtifactsFailure(failure: HubFailure): Throwable {
        if (failure.kind == HubError.PairingExpired) return failure
        val status = failure.status ?: return failure
        val parsed = failure.body?.let { runCatching { JsonCodec.decodeFromString<ErrorBody>(it) }.getOrNull() }
        val code = parsed?.code?.trim()?.takeIf(String::isNotEmpty)
            ?: failure.code?.trim()?.takeIf(String::isNotEmpty)
        val serverMessage = parsed?.error?.trim()?.takeIf(String::isNotEmpty)
            ?: parsed?.message?.trim()?.takeIf(String::isNotEmpty)
            ?: failure.message.takeIf(String::isNotBlank)
        return ArtifactsApiException(
            code = code,
            serverMessage = serverMessage,
            httpStatus = status,
            cause = failure,
        )
    }

    private fun checkCurrent() {
        if (!isCurrent()) throw CancellationException("Pairing changed")
    }

    private fun emptyBody(): RequestBody = ByteArray(0).toRequestBody(null)

    private fun artifactPath(id: String, suffix: String? = null): String {
        val segments = buildList {
            add("api")
            add("v1")
            add("artifacts")
            add(id)
            if (suffix != null) add(suffix)
        }
        return buildPath(segments)
    }

    private fun draftPath(draftId: String, suffix: String? = null): String {
        val segments = buildList {
            add("api")
            add("v1")
            add("artifact-drafts")
            add(draftId)
            if (suffix != null) add(suffix)
        }
        return buildPath(segments)
    }

    private fun buildPath(segments: List<String>, query: Map<String, String> = emptyMap()): String {
        val builder = HttpUrl.Builder().scheme("https").host("example.com")
        for (segment in segments) builder.addPathSegment(segment)
        for ((k, v) in query) builder.addQueryParameter(k, v)
        val built = builder.build()
        val encodedQuery = built.encodedQuery
        return if (encodedQuery.isNullOrEmpty()) built.encodedPath else "${built.encodedPath}?$encodedQuery"
    }

    companion object {
        internal const val CONFIG_PATH = "/api/v1/artifacts/config"
        internal const val ARTIFACTS_PATH = "/api/v1/artifacts"
        internal const val DRAFTS_PATH = "/api/v1/artifact-drafts"
        internal const val OWNER_SESSION_PATH = "/api/v1/artifacts/owner-session"
    }
}
