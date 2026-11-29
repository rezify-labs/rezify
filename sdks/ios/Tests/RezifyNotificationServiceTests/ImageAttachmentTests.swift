import XCTest
@testable import RezifyNotificationService

final class ImageAttachmentTests: XCTestCase {
    func testOnlyHttpsImagesAreFetched() {
        XCTAssertNotNil(ImageAttachment.url(["rezify": ["image": "https://cdn.example.com/a.png"]]))
        for bad in ["http://cdn.example.com/a.png", "file:///etc/passwd", "", "https://"] {
            XCTAssertNil(ImageAttachment.url(["rezify": ["image": bad]]), bad)
        }
        XCTAssertNil(ImageAttachment.url(["image": "https://cdn.example.com/a.png"]))
    }

    func testOnlyImagesOfASensibleSizeAreKept() throws {
        func file(_ n: Int) throws -> URL {
            let u = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
            try Data(count: n).write(to: u)
            return u
        }
        XCTAssertEqual(ImageAttachment.save(try file(3), mimeType: "image/PNG")?.pathExtension, "png")
        XCTAssertNil(ImageAttachment.save(try file(3), mimeType: "text/html"))
        XCTAssertNil(ImageAttachment.save(try file(0), mimeType: "image/png"))
        XCTAssertNil(ImageAttachment.save(try file(ImageAttachment.maxBytes + 1), mimeType: "image/png"))
    }
}
