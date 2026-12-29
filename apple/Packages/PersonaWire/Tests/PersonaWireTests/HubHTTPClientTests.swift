import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import Testing
@testable import PersonaWire

@Suite("HubPath and HubHTTPClient")
struct HubHTTPClientTests {
    @Test func hubPathSegmentEscapesReservedAndDotSegments() {
        #expect(HubPath.segment("plain-id_1.0~a") == "plain-id_1.0~a")
        #expect(HubPath.segment(".") == "%2E")
        #expect(HubPath.segment("..") == "%2E%2E")
        #expect(HubPath.segment("a/b?c=1#frag%20") == "a%2Fb%3Fc%3D1%23frag%2520")
        #expect(HubPath.segment("中文 space+plus") == "%E4%B8%AD%E6%96%87%20space%2Bplus")
        #expect(HubPath.segment("") == "")
    }

    @Test func hubPathValidatedSegmentRejectsEmptyAndDotSegments() {
        #expect(HubPath.validatedSegment("") == nil)
        #expect(HubPath.validatedSegment(".") == nil)
        #expect(HubPath.validatedSegment("..") == nil)
        #expect(HubPath.validatedSegment("a/b") == "a%2Fb")
        #expect(HubPath.validatedSegment("v1.2") == "v1.2")
    }

    @Test func redirectPoliciesEnforceBlockSameOriginAndCustomRules() async throws {
        let origin = try #require(URL(string: "https://hub.example.com/api/v1/health"))
        let sameOriginTarget = try #require(URL(string: "https://hub.example.com/api/v1/other"))
        let crossOriginTarget = try #require(URL(string: "https://evil.example.com/steal"))
        let cfLoginTarget = try #require(URL(string: "https://team.cloudflareaccess.com/cdn-cgi/access/login"))
        let redirect = try #require(HTTPURLResponse(
            url: origin,
            statusCode: 302,
            httpVersion: "HTTP/1.1",
            headerFields: ["Location": sameOriginTarget.absoluteString]
        ))

        var originalWithAccess = URLRequest(url: origin)
        originalWithAccess.setValue("secret", forHTTPHeaderField: CloudflareAccess.secretHeader)

        #expect(HubRedirectPolicy.blockAll.resolve(
            response: redirect,
            newRequest: URLRequest(url: sameOriginTarget),
            originalRequest: originalWithAccess
        ) == nil)

        #expect(HubRedirectPolicy.sameOrigin.resolve(
            response: redirect,
            newRequest: URLRequest(url: sameOriginTarget),
            originalRequest: originalWithAccess
        )?.url == sameOriginTarget)

        #expect(HubRedirectPolicy.sameOrigin.resolve(
            response: redirect,
            newRequest: URLRequest(url: crossOriginTarget),
            originalRequest: originalWithAccess
        ) == nil)

        #expect(HubRedirectPolicy.cloudflareAccess.resolve(
            response: redirect,
            newRequest: URLRequest(url: cfLoginTarget),
            originalRequest: originalWithAccess
        ) == nil)

        #expect(HubRedirectPolicy.cloudflareAccess.resolve(
            response: redirect,
            newRequest: URLRequest(url: crossOriginTarget),
            originalRequest: originalWithAccess
        ) == nil)

        let customPolicy = HubRedirectPolicy.custom { _, next, _ in
            guard next.url?.host == "hub.example.com" else { return nil }
            var clean = URLRequest(url: next.url!)
            clean.httpShouldHandleCookies = false
            return clean
        }
        let cleaned = customPolicy.resolve(
            response: redirect,
            newRequest: URLRequest(url: sameOriginTarget),
            originalRequest: originalWithAccess
        )
        #expect(cleaned?.url == sameOriginTarget)
        #expect(cleaned?.httpShouldHandleCookies == false)
        #expect(customPolicy.resolve(
            response: redirect,
            newRequest: URLRequest(url: crossOriginTarget),
            originalRequest: originalWithAccess
        ) == nil)

        let delegate = HubRedirectPolicyDelegate.blockAll
        let task = URLSession.shared.dataTask(with: origin)
        let decided: URLRequest? = await withCheckedContinuation { continuation in
            delegate.urlSession(
                URLSession.shared,
                task: task,
                willPerformHTTPRedirection: redirect,
                newRequest: URLRequest(url: sameOriginTarget)
            ) { next in
                continuation.resume(returning: next)
            }
        }
        #expect(decided == nil)
    }

    @Test func errorEnvelopeDecodesBoundedPayloadAndRetryablePresence() {
        let data = Data(#"{"code":"not_found","error":"missing item","retryable":false}"#.utf8)
        let envelope = HubHTTPErrorEnvelope.decode(from: data)
        #expect(envelope?.code == "not_found")
        #expect(envelope?.error == "missing item")
        #expect(envelope?.retryable == false)
        #expect(envelope?.hasRetryableKey == true)

        let noRetryable = HubHTTPErrorEnvelope.decode(from: Data(#"{"code":"rate_limited"}"#.utf8))
        #expect(noRetryable?.code == "rate_limited")
        #expect(noRetryable?.retryable == nil)
        #expect(noRetryable?.hasRetryableKey == false)

        let oversized = Data(repeating: 0x20, count: 70_000)
        #expect(HubHTTPErrorEnvelope.decode(from: oversized) == nil)
    }

    @Test func requestBuilderEscapesSegmentsPlusQueryAndAppliesHeaders() throws {
        let base = try #require(URL(string: "HTTPS://hub.example.com/sub/"))
        let url = try #require(HubHTTPRequestBuilder.apiURL(
            baseURL: base,
            segments: ["tasks", "a/b", "..", "detail"],
            query: [URLQueryItem(name: "q", value: "c++ guide")],
            requireCleanBase: true,
            validateSegments: false,
            escapePlusInQuery: true
        ))
        #expect(url.absoluteString == "https://hub.example.com/sub/api/v1/tasks/a%2Fb/%2E%2E/detail?q=c%2B%2B%20guide")

        #expect(HubHTTPRequestBuilder.apiURL(
            baseURL: base,
            segments: ["tasks", ".."],
            validateSegments: true
        ) == nil)

        let dirtyBase = try #require(URL(string: "https://hub.example.com/?x=1"))
        #expect(HubHTTPRequestBuilder.apiURL(baseURL: dirtyBase, segments: ["managers"], requireCleanBase: true) == nil)

        let access = try #require(HubAccess(clientID: "cid", clientSecret: "csec"))
        let req = HubHTTPRequestBuilder.build(
            url: url,
            method: "POST",
            body: Data(#"{"ok":true}"#.utf8),
            bearerToken: "tok_1",
            managerID: "assistant",
            access: access,
            accessHubURL: base,
            accept: "application/json",
            acceptLanguage: "en"
        )
        #expect(req.httpMethod == "POST")
        #expect(req.value(forHTTPHeaderField: "Authorization") == "Bearer tok_1")
        #expect(req.value(forHTTPHeaderField: HubHTTPRequestBuilder.managerHeader) == "assistant")
        #expect(req.value(forHTTPHeaderField: CloudflareAccess.idHeader) == "cid")
        #expect(req.value(forHTTPHeaderField: CloudflareAccess.secretHeader) == "csec")
        #expect(req.value(forHTTPHeaderField: "Accept") == "application/json")
        #expect(req.value(forHTTPHeaderField: "Accept-Language") == "en")
        #expect(req.value(forHTTPHeaderField: "Content-Type") == "application/json")

        let a = try #require(URL(string: "HTTPS://Hub.Example.com:443/api/v1/managers"))
        let b = try #require(URL(string: "https://hub.example.com/api/v1/managers"))
        #expect(HubHTTPRequestBuilder.urlsMatch(a, b))
    }
}
