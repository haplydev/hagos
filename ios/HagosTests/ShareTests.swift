import Foundation
import Testing
import UIKit
@testable import Hagos

@MainActor
struct ShareTests {
    let address = try! HubAddress.parse("https://mac.tail1234.ts.net:8400")

    @Test func previewThenStartWithOverride() async throws {
        let fake = FakeHub()
        fake.answers["/api/hub"] = (200, "application/json", #"{"app":"hagos"}"#)
        fake.answers["/api/route"] = (200, "application/json", #"{"repo":"o/cart","repos":["o/cart","o/web"],"reason":"Matched cart"}"#)
        fake.answers["/api/start"] = (200, "application/json", #"{"id":"job1","message":"Starting"}"#)
        let client = ShareClient(address: address, fetch: fake.probe.fetch)
        let text = "Fix cart\n--ship"

        let result = try await client.choices(text: text)
        #expect(result.repo == "o/cart")
        #expect(fake.asked.map { $0.url?.path } == ["/api/hub", "/api/route"])
        let preview = try #require(fake.asked.last?.httpBody)
        #expect(try JSONDecoder().decode([String: String].self, from: preview) == ["text": text])

        let data = Data([0xff, 0xd8, 0xff])
        try await client.start(text: text, repo: "o/web", images: [data])
        #expect(fake.asked.count == 3)
        let request = try #require(fake.asked.last)
        #expect(request.url?.absoluteString == address.origin + "/api/start")
        #expect(request.httpMethod == "POST")
        #expect(!request.httpShouldHandleCookies)
        #expect(request.value(forHTTPHeaderField: "Content-Type") == "application/json")
        let body = try #require(request.httpBody)
        let json = try #require(JSONSerialization.jsonObject(with: body) as? [String: Any])
        #expect(json["text"] as? String == text)
        #expect(json["repo"] as? String == "o/web")
        #expect(json["photos"] as? [[String: String]] == [["data": data.base64EncodedString()]])
    }

    @Test func previewFailsClosed() async {
        let fake = FakeHub()
        let client = ShareClient(address: address, fetch: fake.probe.fetch)
        fake.answers["/api/hub"] = (200, "application/json", #"{"app":"other"}"#)
        await #expect(throws: ShareError.self) { try await client.choices(text: "Private") }
        #expect(fake.asked.count == 1)
        #expect(fake.asked.first?.httpBody == nil)

        fake.answers["/api/hub"] = (200, "application/json", #"{"app":"hagos"}"#)
        for (code, body) in [(405, ""), (403, ""), (200, #"{"repo":"unknown","repos":["o/a"],"reason":""}"#)] {
            fake.answers["/api/route"] = (code, "application/json", body)
            await #expect(throws: ShareError.self) { try await client.choices(text: "Fix") }
        }
        fake.answers["/api/route"] = (200, "application/json", #"{"repo":"o/a","repos":["o/a"],"reason":""}"#)
        fake.redirectTo = "https://other.tail1234.ts.net/api/route"
        await #expect(throws: ShareError.self) { try await client.choices(text: "Fix") }
        #expect(fake.asked.filter { $0.url?.path == "/api/route" }.count == 3)
        #expect(!fake.asked.contains { $0.url?.path == "/api/start" })
    }

    @Test func rejectedStartAndNoAutomaticRetry() async {
        let fake = FakeHub()
        let client = ShareClient(address: address, fetch: fake.probe.fetch)
        await #expect(throws: ShareError.self) { try await client.start(text: "Fix", repo: "", images: []) }
        await #expect(throws: ShareError.self) {
            try await client.start(text: "Fix", repo: "o/a", images: Array(repeating: Data(), count: 7))
        }
        #expect(fake.asked.isEmpty)

        fake.error = URLError(.timedOut)
        await #expect(throws: ShareError.self) { try await client.start(text: "Fix", repo: "o/a", images: []) }
        #expect(fake.asked.count == 1)
    }

    @Test func imageAndCaption() async throws {
        let format = UIGraphicsImageRendererFormat()
        format.scale = 1
        let renderer = UIGraphicsImageRenderer(size: CGSize(width: 1100, height: 2200), format: format)
        let image = renderer.image { ctx in
            UIColor.orange.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 1100, height: 2200))
        }
        let item = NSExtensionItem()
        item.attachments = [NSItemProvider(object: image), NSItemProvider(object: "Fix the cart" as NSString)]

        let input = try await ShareInput.read([item])

        #expect(input.text == "Fix the cart")
        let photo = try #require(input.photos.first)
        #expect(photo.preview.height == 160)
        #expect(photo.jpeg.starts(with: [0xff, 0xd8, 0xff]))
        #expect(UIImage(data: photo.jpeg)?.size == CGSize(width: 1000, height: 2000))
    }

    @Test func unsupportedInput() async {
        let item = NSExtensionItem()
        item.attachments = [NSItemProvider(object: URL(filePath: "/private/local") as NSURL)]
        await #expect(throws: ShareError.self) { try await ShareInput.read([item]) }
        await #expect(throws: ShareError.self) { try await ShareInput.read([]) }
    }
}
