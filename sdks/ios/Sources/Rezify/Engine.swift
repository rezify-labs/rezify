import Foundation

/// Runs the syncs one at a time and retries while the app is alive; iOS suspends it with the
/// app, and what is left waits on disk for the next start or foreground.
actor Engine {
    private let registration: Registration
    private let client: Client
    private let delays: [Double]
    private let sleep: @Sendable (Double) async -> Void
    private let onHeld: @Sendable () -> Void
    private var running: Task<Void, Never>?
    private var backoff: Task<Void, Never>?
    private var waiters: [CheckedContinuation<Void, Never>] = []
    private var again = false
    private var serverWait = false
    private var attempt = 0

    init(registration: Registration, client: Client, delays: [Double] = [2, 8, 30, 120, 300],
         sleep: @escaping @Sendable (Double) async -> Void = { try? await Task.sleep(nanoseconds: UInt64($0 * 1_000_000_000)) },
         onHeld: @escaping @Sendable () -> Void = {}) {
        self.registration = registration
        self.client = client
        self.delays = delays
        self.sleep = sleep
        self.onHeld = onHeld
    }

    /// Starts a sync, or asks the running one to go round again. Returns when everything is
    /// sent or the next try is being waited for.
    func sync() async {
        again = true
        attempt = 0
        backoff?.cancel() // a new change or a foreground does not wait out an old failure
        if serverWait { return } // the run goes round again once the server's wait is over
        await withCheckedContinuation { k in
            waiters.append(k)
            if running == nil { running = Task { await self.run() } }
        }
    }

    /// Returns when no retry is waiting either. Tests only.
    func idle() async { await running?.value }

    private func run() async {
        while again {
            again = false
            var wait: Double?
            var asked = false
            do {
                try await registration.sync(client)
                try await registration.flushOpens(client)
                attempt = 0
            } catch let e as RezifyError where e.isRetryable {
                asked = e.retryAfter != nil
                // Capped: a wild Retry-After must not stop the retries for good.
                wait = min(max(delays[min(attempt, delays.count - 1)], Double(e.retryAfter ?? 0)), 3600)
                attempt += 1
            } catch {
                // Not worth another try until something changes.
            }
            // Every time, not on the change: the app may have been killed in between.
            if registration.isHeld { onHeld() }
            guard let wait, !again || asked else { continue }
            again = true
            release()
            let pause = Task { [sleep] in await sleep(wait) }
            if !asked { backoff = pause } // a wait the server asked for is kept
            serverWait = asked
            await pause.value
            serverWait = false
            backoff = nil
        }
        // No suspension since `again` was last read, so nothing can slip in between.
        running = nil
        release()
    }

    private func release() {
        let w = waiters
        waiters = []
        w.forEach { $0.resume() }
    }
}
