// Just enough of Flutter's iOS API to type-check the plugin on Linux. Never shipped.
import Foundation
import UIKit
public protocol FlutterBinaryMessenger: AnyObject {}
public typealias FlutterResult = (Any?) -> Void
public let FlutterMethodNotImplemented: NSObject = NSObject()
public final class FlutterMethodCall: NSObject { public var method: String { "" }; public var arguments: Any? { nil } }
public final class FlutterError: NSObject, Error { public init(code: String, message: String?, details: Any?) {} }
public final class FlutterMethodChannel: NSObject { public init(name: String, binaryMessenger: FlutterBinaryMessenger) {} }
public protocol FlutterPluginRegistrar: AnyObject {
    func messenger() -> FlutterBinaryMessenger
    func addMethodCallDelegate(_ d: FlutterPlugin, channel: FlutterMethodChannel)
    func addApplicationDelegate(_ d: FlutterPlugin)
}
public protocol FlutterPlugin: AnyObject { static func register(with registrar: FlutterPluginRegistrar) }
public typealias FlutterEventSink = (Any?) -> Void
public protocol FlutterStreamHandler: AnyObject {
    func onListen(withArguments arguments: Any?, eventSink events: @escaping FlutterEventSink) -> FlutterError?
    func onCancel(withArguments arguments: Any?) -> FlutterError?
}
public final class FlutterEventChannel: NSObject {
    public init(name: String, binaryMessenger: FlutterBinaryMessenger) {}
    public func setStreamHandler(_ h: FlutterStreamHandler?) {}
}
