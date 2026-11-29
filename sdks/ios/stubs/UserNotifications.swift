// Just enough of UserNotifications to type-check the iOS code on Linux. Never shipped.
import Foundation
public let UNNotificationDismissActionIdentifier = "dismiss"
public struct UNAuthorizationOptions: OptionSet, Sendable {
    public let rawValue: UInt; public init(rawValue: UInt) { self.rawValue = rawValue }
    public static let badge = Self(rawValue: 1), sound = Self(rawValue: 2), alert = Self(rawValue: 4)
}
public struct UNNotificationPresentationOptions: OptionSet, Sendable {
    public let rawValue: UInt; public init(rawValue: UInt) { self.rawValue = rawValue }
    public static let badge = Self(rawValue: 1), sound = Self(rawValue: 2), list = Self(rawValue: 8), banner = Self(rawValue: 16)
}
open class UNNotificationAttachment: NSObject { public init(identifier: String, url: URL, options: [AnyHashable: Any]? = nil) throws {} }
open class UNNotificationContent: NSObject {
    public var userInfo: [AnyHashable: Any] { [:] }
}
open class UNMutableNotificationContent: UNNotificationContent { public var attachments: [UNNotificationAttachment] = [] }
open class UNNotificationRequest: NSObject { public var content: UNNotificationContent { .init() } }
open class UNNotification: NSObject { public var request: UNNotificationRequest { .init() } }
open class UNNotificationResponse: NSObject {
    public var notification: UNNotification { .init() }
    public var actionIdentifier: String { "" }
}
// Linux has no optional protocol methods: the chain's `?` calls use optional closures instead.
public protocol UNUserNotificationCenterDelegate: AnyObject {}
extension UNUserNotificationCenterDelegate {
    public var userNotificationCenter: StubDelegateCalls? { nil }
}
@dynamicCallable public struct StubDelegateCalls {
    public func dynamicallyCall(withKeywordArguments a: KeyValuePairs<String, Any?>) {}
}
open class UNUserNotificationCenter: NSObject {
    public static func current() -> UNUserNotificationCenter { .init() }
    public weak var delegate: UNUserNotificationCenterDelegate?
    public func requestAuthorization(options: UNAuthorizationOptions) async throws -> Bool { true }
}
open class UNNotificationServiceExtension: NSObject {
    open func didReceive(_ request: UNNotificationRequest, withContentHandler contentHandler: @escaping (UNNotificationContent) -> Void) {}
    open func serviceExtensionTimeWillExpire() {}
}
