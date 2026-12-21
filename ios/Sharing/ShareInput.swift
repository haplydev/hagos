import Foundation
import ImageIO
import UniformTypeIdentifiers

/// Keep only a small thumbnail for display and the resized JPEG to send.
/// Loading full-resolution UIImages for the whole selection can exhaust
/// the extension's memory before the user gets to the composer.
nonisolated struct SharePhoto: Sendable {
    let jpeg: Data
    let preview: CGImage

    init(file: URL) throws {
        let options = [kCGImageSourceShouldCache: false] as CFDictionary
        guard let source = CGImageSourceCreateWithURL(file as CFURL, options) else {
            throw ShareError("Couldn’t read a photo. Try sharing it from Photos.")
        }
        func thumbnail(_ size: Int) -> CGImage? {
            let options: [CFString: Any] = [
                kCGImageSourceCreateThumbnailFromImageAlways: true,
                kCGImageSourceCreateThumbnailWithTransform: true,
                kCGImageSourceThumbnailMaxPixelSize: size
            ]
            return CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary)
        }
        let data = NSMutableData()
        guard let image = thumbnail(2000), let preview = thumbnail(160),
              let destination = CGImageDestinationCreateWithData(data, UTType.jpeg.identifier as CFString, 1, nil) else {
            throw ShareError("This image couldn’t be resized. Try a different photo.")
        }
        CGImageDestinationAddImage(destination, image, [kCGImageDestinationLossyCompressionQuality: 0.85] as CFDictionary)
        guard CGImageDestinationFinalize(destination), data.length <= 12 << 20 else {
            throw ShareError("Couldn’t prepare this image. Try a smaller photo.")
        }
        self.jpeg = data as Data
        self.preview = preview
    }
}

struct ShareInput {
    var photos: [SharePhoto] = []
    var text = ""

    static func read(_ items: [NSExtensionItem]) async throws -> Self {
        let providers = items.flatMap { $0.attachments ?? [] }
        var result = Self()
        var lines: [String] = []
        for provider in providers {
            try Task.checkCancellation()
            if provider.hasItemConformingToTypeIdentifier(UTType.image.identifier) {
                guard result.photos.count < 6 else { throw ShareError("Share up to six images at once.") }
                result.photos.append(try await photo(provider))
            } else if provider.hasItemConformingToTypeIdentifier(UTType.url.identifier) {
                lines.append(try await webURL(provider))
            } else if provider.canLoadObject(ofClass: NSString.self) {
                lines.append(try await string(provider))
            } else {
                throw ShareError("Share images, text or a web link with Hagos.")
            }
        }
        result.text = lines.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !result.text.isEmpty || !result.photos.isEmpty else { throw ShareError("Nothing to share. Try again.") }
        return result
    }

    private static func photo(_ provider: NSItemProvider) async throws -> SharePhoto {
        let type = provider.registeredTypeIdentifiers.first { UTType($0)?.conforms(to: .image) == true }
        return try await withCheckedThrowingContinuation { continuation in
            provider.loadFileRepresentation(forTypeIdentifier: type ?? UTType.image.identifier) { url, error in
                // The provider removes the file when this callback returns.
                guard let url else {
                    continuation.resume(throwing: error ?? ShareError("Couldn’t load the photo. Try again."))
                    return
                }
                continuation.resume(with: Result { try SharePhoto(file: url) })
            }
        }
    }

    private static func webURL(_ provider: NSItemProvider) async throws -> String {
        try await withCheckedThrowingContinuation { continuation in
            provider.loadObject(ofClass: NSURL.self) { item, _ in
                guard let url = item as? URL, let scheme = url.scheme?.lowercased(),
                      ["http", "https"].contains(scheme), url.host != nil else {
                    continuation.resume(throwing: ShareError("Only web links can be shared."))
                    return
                }
                continuation.resume(returning: url.absoluteString)
            }
        }
    }

    private static func string(_ provider: NSItemProvider) async throws -> String {
        try await withCheckedThrowingContinuation { continuation in
            provider.loadObject(ofClass: NSString.self) { item, _ in
                guard let text = item as? String else {
                    continuation.resume(throwing: ShareError("Couldn’t read the shared text. Try again."))
                    return
                }
                continuation.resume(returning: text)
            }
        }
    }
}
