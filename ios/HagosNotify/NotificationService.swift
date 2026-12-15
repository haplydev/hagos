import Foundation
import UserNotifications

/// Decrypt locally. Apple's original generic message is safe to show
/// if the key was removed, the phone is locked or we run out of time.
final class NotificationService: UNNotificationServiceExtension {
    private let lock = NSLock()
    private var finish: ((UNNotificationContent?) -> Void)?

    override func didReceive(_ request: UNNotificationRequest, withContentHandler handler: @escaping (UNNotificationContent) -> Void) {
        lock.withLock { finish = { handler($0 ?? request.content) } }
        guard let message = PushMessage.open(request.content.userInfo),
              let content = request.content.mutableCopy() as? UNMutableNotificationContent else {
            complete(nil)
            return
        }
        content.title = message.content.title
        content.subtitle = message.name
        content.body = message.content.body
        complete(content)
    }

    override func serviceExtensionTimeWillExpire() { complete(nil) }

    private func complete(_ content: UNNotificationContent?) {
        let handler = lock.withLock {
            defer { finish = nil }
            return finish
        }
        handler?(content)
    }
}
