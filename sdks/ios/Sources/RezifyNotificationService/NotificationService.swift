#if os(iOS) || REZIFY_UIKIT_STUBS
import Foundation
import UserNotifications
#if canImport(FoundationNetworking)
import FoundationNetworking // the Linux type-check only
#endif

/// Shows the image of a Rezify push. Make your Notification Service Extension's principal
/// class a subclass of this. A failed download shows the notification without the image.
open class RezifyNotificationService: UNNotificationServiceExtension {
    private let lock = NSLock()
    private var handler: ((UNNotificationContent) -> Void)?
    private var content: UNNotificationContent?
    private var task: URLSessionDownloadTask?

    open override func didReceive(_ request: UNNotificationRequest, withContentHandler contentHandler: @escaping (UNNotificationContent) -> Void) {
        lock.lock()
        handler = contentHandler
        content = request.content
        lock.unlock()
        guard let image = ImageAttachment.url(request.content.userInfo),
              let mutable = request.content.mutableCopy() as? UNMutableNotificationContent else { return deliver(request.content) }
        let t = URLSession(configuration: .ephemeral).downloadTask(with: image) { [weak self] file, response, _ in
            if let file, let http = response as? HTTPURLResponse, http.statusCode == 200, http.url?.scheme == "https",
               let saved = ImageAttachment.save(file, mimeType: http.mimeType),
               let attachment = try? UNNotificationAttachment(identifier: "rezify-image", url: saved) {
                mutable.attachments = [attachment]
            }
            self?.deliver(mutable)
        }
        lock.lock()
        task = t
        lock.unlock()
        t.resume()
    }

    open override func serviceExtensionTimeWillExpire() {
        lock.lock()
        let c = content
        task?.cancel()
        lock.unlock()
        if let c { deliver(c) }
    }

    private func deliver(_ c: UNNotificationContent) {
        lock.lock()
        let h = handler
        handler = nil // once: the download and the time limit can both finish
        lock.unlock()
        h?(c)
    }
}
#endif
