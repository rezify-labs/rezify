import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
@testable import Rezify

struct Seen {
    let method: String, path: String, headers: [String: String], body: [String: Any]
    var user: String? { headers["X-Rezify-Subscriber-Id"] }
    var hash: String? { headers["X-Rezify-Subscriber-Hash"] }
}

/// Answers from a queue (then 200 {}) and records every request.
final class FakeServer: Transport, @unchecked Sendable {
    struct Answer { var status = 200; var body = "{}"; var headers: [String: String] = [:]; var unreachable = false }

    private let lock = NSLock()
    private var answers: [Answer] = []
    private var seen: [Seen] = []
    var onRequest: ((Seen) async -> Void)?

    var requests: [Seen] { lock.lock(); defer { lock.unlock() }; return seen }
    func answer(_ a: Answer...) { lock.lock(); answers += a; lock.unlock() }
    func status(_ s: Int) { answer(Answer(status: s)) }
    func ok(_ n: Int = 1) { for _ in 0..<n { answer(Answer()) } }

    fileprivate func record(_ s: Seen) -> Answer {
        lock.lock(); defer { lock.unlock() }
        seen.append(s)
        return answers.isEmpty ? Answer() : answers.removeFirst()
    }

    func send(_ r: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let body = r.httpBody.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] } ?? [:]
        let s = Seen(method: r.httpMethod ?? "", path: r.url!.path, headers: r.allHTTPHeaderFields ?? [:], body: body)
        let a = record(s)
        await onRequest?(s)
        if a.unreachable { throw URLError(.notConnectedToInternet) }
        return (Data(a.body.utf8), HTTPURLResponse(url: r.url!, statusCode: a.status, httpVersion: "HTTP/1.1", headerFields: a.headers)!)
    }
}

extension FakeServer {
    /// The next answer as a stream that stays open when `hold`.
    func stream(_ r: URLRequest) -> AsyncThrowingStream<StreamPart, Error> {
        AsyncThrowingStream { k in
            let s = Seen(method: r.httpMethod ?? "", path: r.url!.path, headers: r.allHTTPHeaderFields ?? [:], body: [:])
            let a = record(s)
            if a.unreachable { return k.finish(throwing: URLError(.notConnectedToInternet)) }
            k.yield(.head(HTTPURLResponse(url: r.url!, statusCode: a.status, httpVersion: "HTTP/1.1", headerFields: a.headers)!))
            for b in a.body.utf8 { k.yield(.body(Data([b]))) }
            k.finish()
        }
    }
}

final class MemoryStore: KeyValue, @unchecked Sendable {
    private let lock = NSLock()
    private var m: [String: String] = [:]
    var isReady = true
    func snapshot() -> [String: String] { lock.lock(); defer { lock.unlock() }; return m }
    func update<T>(_ body: @escaping (inout [String: String]) -> T) -> T { lock.lock(); defer { lock.unlock() }; return body(&m) }
}

func makeClient(_ t: Transport, _ url: String = "http://127.0.0.1:1", _ key: String = "pk_test_abc") throws -> Client {
    try Client(baseURL: URL(string: url)!, appKey: key, transport: t)
}

func uid(_ id: String, _ hash: String) -> Identity { try! Identity(externalId: id, hash: hash) }

let nid1 = "01930000-0000-7000-8000-000000000001"
let nid2 = "01930000-0000-7000-8000-000000000002"
