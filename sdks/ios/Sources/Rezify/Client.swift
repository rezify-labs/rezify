import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Sends one request and returns its answer without following redirects; a fake in tests.
protocol Transport: Sendable {
    func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse)

    /// The answer's head, then its body as it arrives. Ending the iteration closes the connection.
    func stream(_ request: URLRequest) -> AsyncThrowingStream<StreamPart, Error>
}

enum StreamPart: Sendable {
    case head(HTTPURLResponse)
    case body(Data)
}

/// The client API (spec 9.4): the app key names the environment, the identity is optional.
struct Client: Sendable {
    static let sdkVersion = "0.1.0"

    let base: String
    let appKey: String
    private let transport: Transport

    init(baseURL: URL, appKey: String, transport: Transport) throws {
        guard appKey.hasPrefix("pk_live_") || appKey.hasPrefix("pk_test_") else {
            throw RezifyError.invalidArgument("appKey must be the environment's public key (pk_live_... or pk_test_...)")
        }
        let scheme = baseURL.scheme?.lowercased()
        guard baseURL.host?.isEmpty == false, baseURL.query == nil, baseURL.fragment == nil,
              scheme == "https" || (scheme == "http" && appKey.hasPrefix("pk_test_")) else {
            throw RezifyError.invalidArgument("baseURL must be https (plain http only with a development pk_test_ key)")
        }
        var s = baseURL.absoluteString
        while s.hasSuffix("/") { s.removeLast() }
        self.base = s
        self.appKey = appKey
        self.transport = transport
    }

    func registerDevice(_ identity: Identity?, token: String, appVersion: String, installationId: String) async throws {
        _ = try await call("POST", "/v1/client/devices", identity, [
            "platform": "PLATFORM_IOS",
            "provider": "PROVIDER_APNS",
            "token": token,
            "appVersion": String(appVersion.prefix(64)),
            "manufacturer": "Apple",
            "installationId": installationId,
        ])
    }

    func deactivateDevice(_ identity: Identity?, token: String) async throws {
        _ = try await call("POST", "/v1/client/devices:deactivate", identity, ["provider": "PROVIDER_APNS", "token": token])
    }

    func reportOpened(token: String, notificationId: String) async throws {
        _ = try await call("POST", "/v1/client/opens", nil, [
            "notificationId": notificationId, "provider": "PROVIDER_APNS", "token": token,
        ])
    }

    func getPreferences(_ identity: Identity) async throws -> Preferences {
        let o = try await call("GET", "/v1/client/preferences", identity, nil)
        // proto3 JSON leaves out false, 0 and "".
        let prefs = (o["preferences"] as? [[String: Any]] ?? []).map {
            Preference(category: $0["category"] as? String ?? "", enabled: $0["enabled"] as? Bool ?? false)
        }
        let quiet = (o["quietHours"] as? [String: Any]).map {
            QuietHours(startMinute: $0["startMinute"] as? Int ?? 0, endMinute: $0["endMinute"] as? Int ?? 0,
                       timezone: $0["timezone"] as? String ?? "")
        }
        return Preferences(preferences: prefs, quietHours: quiet)
    }

    func setPreferences(_ identity: Identity, _ preferences: [Preference], quietHours: QuietHours?, clearQuietHours: Bool) async throws {
        if let q = quietHours, !q.isValid {
            throw RezifyError.invalidArgument("quiet hours are minutes after midnight, 0 to 1439, and start must differ from end")
        }
        var body: [String: Any] = ["preferences": preferences.map {
            ["category": $0.category, "channel": "CHANNEL_PUSH", "enabled": $0.enabled] as [String: Any]
        }]
        if let q = quietHours {
            body["quietHours"] = ["startMinute": q.startMinute, "endMinute": q.endMinute, "timezone": q.timezone] as [String: Any]
        }
        if clearQuietHours { body["clearQuietHours"] = true }
        _ = try await call("PUT", "/v1/client/preferences", identity, body)
    }

    func listInbox(_ identity: Identity, _ view: InboxView, pageSize: Int, pageToken: String) async throws -> InboxPage {
        var query = "pageSize=\(pageSize)"
        if view != .inbox { query += "&view=INBOX_VIEW_\(view.rawValue.uppercased())" }
        if !pageToken.isEmpty { query += "&pageToken=" + (pageToken.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? "") }
        let o = try await call("GET", "/v1/client/inbox?" + query, identity, nil)
        let items = (o["items"] as? [[String: Any]] ?? []).map { i in
            InboxItem(notificationId: i["notificationId"] as? String ?? "", title: i["title"] as? String ?? "",
                      body: i["body"] as? String ?? "", imageUrl: i["imageUrl"] as? String ?? "",
                      data: i["data"] as? [String: String] ?? [:], category: i["category"] as? String ?? "",
                      createdAt: i["createdAt"] as? String ?? "", read: i["read"] as? Bool ?? false,
                      archived: i["archived"] as? Bool ?? false)
        }
        return InboxPage(items: items, nextPageToken: o["nextPageToken"] as? String ?? "", unread: o["unread"] as? Int ?? 0)
    }

    func updateInbox(_ identity: Identity, _ ids: [String], _ action: InboxAction) async throws -> Int {
        let o = try await call("POST", "/v1/client/inbox:update", identity,
                               ["notificationIds": ids, "action": "INBOX_ACTION_\(action.rawValue.uppercased())"])
        return o["unread"] as? Int ?? 0
    }

    func markAllInboxRead(_ identity: Identity, before: String) async throws -> Int {
        let o = try await call("POST", "/v1/client/inbox:readAll", identity, ["before": before])
        return o["unread"] as? Int ?? 0
    }

    /// Reads one stream until it ends.
    func inboxStream(_ identity: Identity, onEvent: @Sendable (_ event: String, _ data: String) -> Void) async throws {
        var r = try request("GET", "/v1/client/inbox/stream", identity)
        r.timeoutInterval = 60 // of silence: the server sends something every 25 s
        r.cachePolicy = .reloadIgnoringLocalCacheData
        r.setValue("text/event-stream", forHTTPHeaderField: "Accept")
        r.setValue("identity", forHTTPHeaderField: "Accept-Encoding") // compression would hold events back
        var refusal: HTTPURLResponse?
        var body = Data(), line = Data(), event = ""
        do {
            for try await part in transport.stream(r) {
                switch part {
                case .head(let h):
                    if !(200...299).contains(h.statusCode) {
                        refusal = h
                    } else if h.value(forHTTPHeaderField: "Content-Type")?.hasPrefix("text/event-stream") != true {
                        // A page from a proxy or a captive portal is not a stream, whatever its status.
                        throw RezifyError.server(status: 404, message: "no event stream here", retryAfterSeconds: nil)
                    }
                case .body(let d) where refusal != nil:
                    if body.count < 65_536 { body.append(d) }
                case .body(let d):
                    for b in d {
                        if b != 0x0A {
                            guard line.count < 65_536 else { throw RezifyError.server(status: 0, message: "not an event stream", retryAfterSeconds: nil) }
                            line.append(b)
                            continue
                        }
                        if line.last == 0x0D { line.removeLast() }
                        let l = String(decoding: line, as: UTF8.self)
                        line.removeAll(keepingCapacity: true)
                        if l.isEmpty {
                            event = ""
                        } else if l.hasPrefix("event:") {
                            event = l.dropFirst(6).trimmingCharacters(in: .whitespaces)
                        } else if l.hasPrefix("data:") {
                            try Task.checkCancellation()
                            onEvent(event, l.dropFirst(5).trimmingCharacters(in: .whitespaces))
                            if event == "replaced" { return }
                        }
                    }
                }
            }
        } catch let e as RezifyError {
            throw e
        } catch {
            try Task.checkCancellation()
            throw RezifyError.server(status: 0, message: "could not reach Rezify", retryAfterSeconds: nil)
        }
        try Task.checkCancellation()
        if let refusal { throw Client.refused(refusal, (try? JSONSerialization.jsonObject(with: body)) as? [String: Any]) }
    }

    private static func refused(_ answer: HTTPURLResponse, _ json: [String: Any]?) -> RezifyError {
        let message = (json?["message"] as? String).flatMap { $0.isEmpty ? nil : $0 } ?? "Rezify answered \(answer.statusCode)"
        let retry = answer.value(forHTTPHeaderField: "Retry-After").flatMap {
            Int($0.trimmingCharacters(in: .whitespaces))
        }
        return .server(status: answer.statusCode, message: String(message.prefix(300)), retryAfterSeconds: retry)
    }

    private func request(_ method: String, _ path: String, _ identity: Identity?) throws -> URLRequest {
        guard let url = URL(string: base + path) else { throw RezifyError.invalidArgument("baseURL is not a valid URL") }
        var r = URLRequest(url: url)
        r.httpMethod = method
        r.timeoutInterval = 15
        r.setValue("application/json", forHTTPHeaderField: "Accept")
        r.setValue("rezify-ios/\(Client.sdkVersion)", forHTTPHeaderField: "User-Agent")
        r.setValue(appKey, forHTTPHeaderField: "X-Rezify-App-Key")
        if let identity {
            r.setValue(identity.externalId, forHTTPHeaderField: "X-Rezify-Subscriber-Id")
            r.setValue(identity.hash, forHTTPHeaderField: "X-Rezify-Subscriber-Hash")
        }
        return r
    }

    private func call(_ method: String, _ path: String, _ identity: Identity?, _ body: [String: Any]?) async throws -> [String: Any] {
        var r = try request(method, path, identity)
        if let body {
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
            r.httpBody = try JSONSerialization.data(withJSONObject: body)
        }
        let data: Data, answer: HTTPURLResponse
        do {
            (data, answer) = try await transport.send(r)
        } catch {
            // The underlying error is dropped: its userInfo holds the request's URL and more.
            throw RezifyError.server(status: 0, message: "could not reach Rezify", retryAfterSeconds: nil)
        }
        let json = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        guard (200...299).contains(answer.statusCode) else {
            throw Client.refused(answer, json)
        }
        if data.isEmpty { return [:] }
        guard let json else {
            // A 2xx that is not JSON is something in the way (a captive portal, say).
            throw RezifyError.server(status: 0, message: "unexpected answer from the server", retryAfterSeconds: nil)
        }
        return json
    }
}

/// An ephemeral URLSession: no cookies or cache on disk, and no redirects, which would
/// resend the user's hash elsewhere.
final class URLSessionTransport: NSObject, Transport, URLSessionTaskDelegate, @unchecked Sendable {
    private var session: URLSession!

    override init() {
        super.init()
        let c = URLSessionConfiguration.ephemeral
        c.timeoutIntervalForResource = 30
        c.httpShouldSetCookies = false
        session = URLSession(configuration: c, delegate: self, delegateQueue: nil)
    }

    func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        try await withCheckedThrowingContinuation { k in
            session.dataTask(with: request) { data, response, error in
                if let http = response as? HTTPURLResponse, error == nil {
                    k.resume(returning: (data ?? Data(), http))
                } else {
                    k.resume(throwing: error ?? URLError(.badServerResponse))
                }
            }.resume()
        }
    }

    func stream(_ request: URLRequest) -> AsyncThrowingStream<StreamPart, Error> {
        AsyncThrowingStream { k in
            let c = URLSessionConfiguration.ephemeral
            c.timeoutIntervalForResource = 2 * 3600 // the server ends a stream after an hour
            c.httpShouldSetCookies = false
            let s = URLSession(configuration: c, delegate: StreamDelegate(k), delegateQueue: nil)
            k.onTermination = { _ in s.invalidateAndCancel() }
            s.dataTask(with: request).resume()
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}

private final class StreamDelegate: NSObject, URLSessionDataDelegate, @unchecked Sendable {
    private let k: AsyncThrowingStream<StreamPart, Error>.Continuation

    init(_ k: AsyncThrowingStream<StreamPart, Error>.Continuation) { self.k = k }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive response: URLResponse,
                    completionHandler: @escaping (URLSession.ResponseDisposition) -> Void) {
        guard let http = response as? HTTPURLResponse else { return completionHandler(.cancel) }
        k.yield(.head(http))
        completionHandler(.allow)
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        k.yield(.body(data))
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        k.finish(throwing: error)
    }

    // A redirect would resend the hash elsewhere.
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}
