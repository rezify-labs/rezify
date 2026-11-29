import Foundation

/// Small persistent key-value storage; a file in the app, memory in tests.
protocol KeyValue: AnyObject, Sendable {
    /// False while the device is still locked after a restart and the file cannot be read.
    var isReady: Bool { get }
    func snapshot() -> [String: String]
    /// Changes the values in one step. `body` may run again later, on the stored values.
    func update<T>(_ body: @escaping (inout [String: String]) -> T) -> T
}

/// The SDK's state (token, installation id, the user's hash) as one JSON file, kept out of
/// backups: it belongs to this device, and a restore must not move it to another.
final class FileStore: KeyValue, @unchecked Sendable {
    private let url: URL
    private let lock = NSLock()
    private let read: (URL) throws -> Data
    private var cache: [String: String]?
    // Changes made while the file is unreadable, replayed in order once it can be read:
    // starting over would lose the user and write over their state.
    private var waiting: [(inout [String: String]) -> Void] = []

    init(url: URL, read: @escaping (URL) throws -> Data = { try Data(contentsOf: $0) }) {
        self.url = url
        self.read = read
    }

    var isReady: Bool { locked { load() != nil } }

    func snapshot() -> [String: String] { locked { load() ?? pendingView() } }

    func update<T>(_ body: @escaping (inout [String: String]) -> T) -> T {
        locked {
            guard var m = load() else {
                // The whole change is replayed on the real values: a diff against an empty view
                // would lose a removal such as a logout.
                var view = pendingView()
                waiting.append { _ = body(&$0) }
                return body(&view)
            }
            let before = m
            let result = body(&m)
            if m != before {
                cache = m
                save(m)
            }
            return result
        }
    }

    private func pendingView() -> [String: String] {
        var m: [String: String] = [:]
        waiting.forEach { $0(&m) }
        return m
    }

    private func load() -> [String: String]? {
        if let cache { return cache }
        var m: [String: String] = [:]
        do {
            let data = try read(url)
            // A damaged file starts over: the next sync registers again.
            m = (try? JSONDecoder().decode([String: String].self, from: data)) ?? [:]
        } catch {
            let e = error as NSError
            let missing = (e.domain == NSCocoaErrorDomain && (e.code == CocoaError.fileReadNoSuchFile.rawValue || e.code == CocoaError.fileNoSuchFile.rawValue))
            guard missing || !FileManager.default.fileExists(atPath: url.path) else { return nil }
        }
        let replay = !waiting.isEmpty
        waiting.forEach { $0(&m) }
        waiting = []
        cache = m
        if replay { save(m) }
        return m
    }

    private func save(_ m: [String: String]) {
        // Kept in memory when the disk is full; the next change tries again.
        guard let data = try? JSONEncoder().encode(m) else { return }
        let dir = url.deletingLastPathComponent()
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        #if os(iOS)
        try? data.write(to: url, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
        #else
        try? data.write(to: url, options: .atomic)
        #endif
        #if !os(Linux)
        // On the file too, after every atomic write: the new file does not inherit it.
        for u in [dir, url] {
            var u = u
            var v = URLResourceValues()
            v.isExcludedFromBackup = true
            try? u.setResourceValues(v)
        }
        #endif
    }

    private func locked<T>(_ body: () -> T) -> T {
        lock.lock()
        defer { lock.unlock() }
        return body()
    }
}
