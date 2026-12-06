package persona.spacepro.pairing

import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import persona.core.contracts.api.PairingRequest
import persona.core.domain.Pairing
import persona.core.hub.HubPairingClient
import java.net.URI
import java.net.URLDecoder
import java.net.URLEncoder
import java.nio.charset.StandardCharsets

/** Parsed pairing input accepted from headset QR scanning, deep links, auto-pair provisioning, or manual entry. */
data class ParsedPairingInput(
    val url: String,
    val token: String,
    val hubId: String? = null,
    val fingerprint: String? = null,
    val tlsPort: Int? = null,
    val alternates: List<String> = emptyList(),
    val systemOrigins: Set<String> = emptySet(),
    val deviceId: String? = null,
) {
    override fun toString(): String =
        "ParsedPairingInput(url=$url, hubId=$hubId, tlsPort=$tlsPort, alternates=${alternates.size}, token=<redacted>)"
}

object PairingInputParser {
    const val DEFAULT_LOCAL_HTTP_PORT = 18660
    const val DEFAULT_LOCAL_TLS_PORT = 18662
    val AUTO_PAIR_LOOPBACK_PORTS: Set<Int> = setOf(DEFAULT_LOCAL_HTTP_PORT, DEFAULT_LOCAL_TLS_PORT)

    fun parse(rawInput: String, manualToken: String = ""): ParsedPairingInput? {
        val trimmed = rawInput.trim()
        if (trimmed.isEmpty()) return null

        Pairing.parse(trimmed)?.let { parsed ->
            val request = PairingRequest(
                url = parsed.url,
                token = parsed.token,
                hub = parsed.hub,
                fp = parsed.fp,
                tls = parsed.tls,
                alt = parsed.alt,
            )
            val rawAddresses = runCatching { HubPairingClient.addresses(request) }.getOrNull() ?: return null
            val candidates = rawAddresses
                .mapNotNull(::normalizeUrl)
                .distinct()
            val primary = candidates.firstOrNull() ?: return null
            val systemOrigins = setOfNotNull(HubPairingClient.systemTrustedOrigin(request))
            return ParsedPairingInput(
                url = primary,
                token = parsed.token,
                hubId = parsed.hub?.takeIf(String::isNotBlank),
                fingerprint = parsed.fp?.takeIf(String::isNotBlank),
                tlsPort = parsed.tls,
                alternates = candidates.drop(1),
                systemOrigins = systemOrigins,
            )
        }

        val normalizedUrl = normalizeUrl(trimmed) ?: return null
        val token = manualToken.trim()
        if (token.isEmpty()) return null
        return ParsedPairingInput(
            url = normalizedUrl,
            token = token,
        )
    }

    fun isLoopbackPairing(parsed: ParsedPairingInput): Boolean =
        loopbackEndpoint(parsed.url)?.port in AUTO_PAIR_LOOPBACK_PORTS

    fun isLoopbackUrl(rawUrl: String): Boolean = loopbackEndpoint(rawUrl) != null

    /** A private ADB handoff can also select a nonstandard port on the local tunnel. */
    fun isSilentAutoPairAllowed(parsed: ParsedPairingInput, explicitAutoPair: Boolean): Boolean {
        val endpoint = loopbackEndpoint(parsed.url) ?: return false
        return explicitAutoPair || endpoint.port in AUTO_PAIR_LOOPBACK_PORTS
    }

    private fun loopbackEndpoint(rawUrl: String): HttpUrl? {
        val endpoint = normalizeUrl(rawUrl)?.toHttpUrlOrNull() ?: return null
        return endpoint.takeIf { canonicalLoopbackHost(it.host) != null }
    }

    // OkHttp canonicalizes expanded IPv6 addresses before this lookup.
    private fun canonicalLoopbackHost(parsedHost: String): String? = when (parsedHost) {
        "localhost", "127.0.0.1" -> parsedHost
        "::1" -> "[::1]"
        "::ffff:7f00:1" -> "127.0.0.1"
        else -> null
    }

    /**
     * Rewrites a `persona://pair?...` URI produced by `persona-hub pair` so its primary `url` points to
     * `http://127.0.0.1:<httpPort>` (with `tls=<tlsPort>` when pinned) while retaining safe non-loopback `alt`s.
     */
    fun rewriteToLoopback(
        rawPairUri: String,
        httpPort: Int = DEFAULT_LOCAL_HTTP_PORT,
        tlsPort: Int = DEFAULT_LOCAL_TLS_PORT,
    ): String? {
        if (httpPort !in 1..65535 || tlsPort !in 1..65535) return null
        val trimmed = rawPairUri.trim()
        val uri = runCatching { URI(trimmed) }.getOrNull() ?: return null
        if (!uri.scheme.equals("persona", ignoreCase = true) || !uri.host.equals("pair", ignoreCase = true)) {
            return null
        }
        val query = uri.rawQuery?.takeIf(String::isNotBlank) ?: return null
        val params = mutableListOf<Pair<String, String>>()
        for (pair in query.split('&')) {
            if (pair.isEmpty()) continue
            val eq = pair.indexOf('=')
            val key = decodeQuery(if (eq >= 0) pair.substring(0, eq) else pair)
            val value = if (eq >= 0) decodeQuery(pair.substring(eq + 1)) else ""
            params += key to value
        }
        val token = params.firstOrNull { it.first == "token" }?.second?.takeIf(String::isNotBlank) ?: return null
        val hub = params.firstOrNull { it.first == "hub" }?.second?.takeIf(String::isNotBlank)
        val fp = params.firstOrNull { it.first == "fp" }?.second?.takeIf(String::isNotBlank)

        val loopbackHttp = "http://127.0.0.1:$httpPort"
        val outParams = mutableListOf<Pair<String, String>>()
        outParams += "url" to loopbackHttp
        outParams += "token" to token
        hub?.let { outParams += "hub" to it }
        fp?.let {
            outParams += "fp" to it
            outParams += "tls" to tlsPort.toString()
        }
        // Preserve the original hub's pinned HTTPS candidate when the tunnel becomes the primary address.
        val parsed = parse(trimmed)
        val preservedAlts = parsed?.let { listOf(it.url) + it.alternates }.orEmpty().filterNot(::isLoopbackUrl)
        preservedAlts.forEach { outParams += "alt" to it }

        val encodedQuery = outParams.joinToString("&") { (k, v) -> "${encodeQuery(k)}=${encodeQuery(v)}" }
        return "persona://pair?$encodedQuery"
    }

    private fun decodeQuery(raw: String): String =
        URLDecoder.decode(raw, StandardCharsets.UTF_8.name())

    private fun encodeQuery(raw: String): String =
        URLEncoder.encode(raw, StandardCharsets.UTF_8.name())

    private val nonHttpSchemeRegex = Regex("^[a-zA-Z][a-zA-Z0-9+.-]*:(?![0-9]+(?:/|$))")

    fun normalizeUrl(raw: String): String? {
        val candidate = raw.trim().trimEnd('/')
        if (candidate.isEmpty() || candidate.any(Char::isWhitespace)) return null
        val withScheme = when {
            candidate.startsWith("https://", ignoreCase = true) -> candidate
            candidate.startsWith("http://", ignoreCase = true) -> candidate
            "://" in candidate || nonHttpSchemeRegex.containsMatchIn(candidate) -> return null
            else -> "https://$candidate"
        }
        val uri = runCatching { URI(withScheme) }.getOrNull() ?: return null
        return normalizedHubTransport(uri)
    }

    /** Pairing, restored endpoints and WebViews share Android's loopback-only cleartext policy. */
    internal fun normalizedHubTransport(uri: URI): String? {
        val host = uri.host ?: return null
        if (uri.rawUserInfo != null || '%' in host || hasAmbiguousNumericHost(host)) return null
        val parsed = uri.toString().toHttpUrlOrNull() ?: return null
        if (parsed.isHttps) return uri.toString()

        // Use a spelling present in the OS cleartext allowlist even for expanded or mapped loopback.
        val loopback = canonicalLoopbackHost(parsed.host) ?: return null
        return uri.toString().replaceFirst(host, loopback)
    }

    private val numericLabel = Regex("(?i)(?:[0-9]+|0x[0-9a-f]+)")

    private fun hasAmbiguousNumericHost(host: String): Boolean {
        val bare = host.removeSurrounding("[", "]").removeSuffix(".")
        if (':' in bare && '.' !in bare) return false
        val parts = bare.substringAfterLast(':').split('.')
        if (parts.any { !numericLabel.matches(it) }) return false
        return parts.size != 4 || parts.any { part ->
            val octet = part.toIntOrNull()
            octet == null || octet !in 0..255 || part != octet.toString()
        }
    }
}
