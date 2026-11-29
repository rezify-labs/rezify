import Foundation

enum ImageAttachment {
    static let maxBytes = 10 << 20 // iOS's limit for an image attachment

    /// The push's image, when it is an https URL.
    static func url(_ userInfo: [AnyHashable: Any]) -> URL? {
        guard let r = userInfo["rezify"] as? [String: Any], let s = r["image"] as? String,
              let u = URL(string: s), u.scheme?.lowercased() == "https", u.host?.isEmpty == false else { return nil }
        return u
    }

    static func fileExtension(_ mimeType: String?) -> String? {
        switch mimeType?.lowercased() {
        case "image/jpeg", "image/jpg": return "jpg"
        case "image/png": return "png"
        case "image/gif": return "gif"
        default: return nil
        }
    }

    /// Moves a finished download to a name iOS recognises as an image.
    static func save(_ file: URL, mimeType: String?) -> URL? {
        guard let ext = fileExtension(mimeType),
              let size = (try? FileManager.default.attributesOfItem(atPath: file.path))?[.size] as? NSNumber,
              size.intValue > 0, size.intValue <= maxBytes else { return nil }
        let to = FileManager.default.temporaryDirectory.appendingPathComponent("rezify-\(UUID().uuidString).\(ext)")
        do {
            try FileManager.default.moveItem(at: file, to: to)
            return to
        } catch {
            return nil
        }
    }
}
