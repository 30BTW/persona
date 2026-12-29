import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import PersonaWire

/// Use the host's authenticated transport with the same credentials and TLS policy as its other Hub requests.
public struct TaskTransport: Sendable {
    public typealias Send = @Sendable (URLRequest) async throws -> (Data, HTTPURLResponse)

    private let baseURL: URL
    private let send: Send

    public init(baseURL: URL, send: @escaping Send) {
        self.baseURL = baseURL
        self.send = send
    }

    package func request(
        _ path: [String],
        method: String = "GET",
        manager: TaskManagerID? = nil,
        query: [URLQueryItem] = [],
        headers: [String: String] = [:],
        body: Data? = nil
    ) async throws -> Response {
        try Task.checkCancellation()
        guard let url = HubHTTPRequestBuilder.apiURL(
            baseURL: baseURL,
            segments: path,
            query: query,
            requireCleanBase: false,
            validateSegments: true,
            escapePlusInQuery: true
        ) else {
            throw TaskRequestError.invalidURL
        }

        let request = HubHTTPRequestBuilder.build(
            url: url,
            method: method,
            body: body,
            managerID: manager?.rawValue,
            headers: headers,
            cachePolicy: .reloadIgnoringLocalCacheData,
            contentTypeOnEmptyBody: false
        )

        let (data, response) = try await send(request)
        try Task.checkCancellation()
        return Response(data: data, http: response)
    }

    package static func decode<T: Decodable>(_ type: T.Type, from data: Data) throws -> T {
        try JSON.strictDecoder.decode(type, from: data)
    }

    package struct Response: Sendable {
        let data: Data
        let http: HTTPURLResponse

        package func checked() throws -> Response {
            guard HubHTTPRequestBuilder.isSuccessStatus(http.statusCode) else {
                let error = HubHTTPErrorEnvelope.decode(from: data)
                throw TaskRequestError.http(status: http.statusCode, code: error?.code, message: error?.error)
            }
            return self
        }

        /// The answer's bytes, for a caller that keeps a copy (`TaskTransport.decode` reads them again).
        package func body() throws -> Data { try checked().data }

        package func decode<T: Decodable>(_ type: T.Type) throws -> T {
            try TaskTransport.decode(type, from: checked().data)
        }
    }
}

public enum TaskRequestError: Error, Equatable, Sendable {
    case invalidURL
    case invalidResponse
    case http(status: Int, code: String?, message: String?)
    case revisionUnavailable
    case revisionConflict(expected: TaskRevision, current: TaskRevision)
    case invalidRevisionScope
    case writeInProgress

    /// A generic proxy or route 404 does not establish that the task is gone.
    public var isTaskNotFound: Bool {
        if case .http(404, "task_not_found", _) = self { return true }
        return false
    }

    /// The hub would not pass a search on (#24893): a manager it would ask does not search. Search the rows loaded.
    public var isSearchUnavailable: Bool {
        if case .http(409, "task_search_unavailable", _) = self { return true }
        return false
    }
}
