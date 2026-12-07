// Just enough of UIKit to type-check the iOS code on Linux. Never shipped.
import Foundation
public struct UIBackgroundTaskIdentifier: Equatable, Sendable { public static let invalid = Self() }
@MainActor open class UIApplication: NSObject {
    public static let shared = UIApplication()
    public nonisolated static let openSettingsURLString = "app-settings:"
    public nonisolated static let willEnterForegroundNotification = Notification.Name("fg")
    public nonisolated static let didEnterBackgroundNotification = Notification.Name("bg")
    public enum State { case active, inactive, background }
    public var applicationState: State { .active }
    public nonisolated static let protectedDataDidBecomeAvailableNotification = Notification.Name("pd")
    public nonisolated override init() {}
    public func registerForRemoteNotifications() {}
    public func unregisterForRemoteNotifications() {}
    public func open(_ url: URL) {}
    public func beginBackgroundTask(withName: String?, expirationHandler: (@MainActor @Sendable () -> Void)?) -> UIBackgroundTaskIdentifier { .invalid }
    public func endBackgroundTask(_ id: UIBackgroundTaskIdentifier) {}
}
