import Foundation
import Testing
#if os(iOS)
@testable import Hagos
#else
@testable import HagosWeb
#endif

struct HubAddressTests {
    @Test(arguments: [
        ("https://mac.tail1234.ts.net:8400", "mac.tail1234.ts.net", 8400),
        ("https://mac.tail1234.ts.net:8400/", "mac.tail1234.ts.net", 8400),
        ("  https://Mac.Tail1234.TS.NET:8400/ \n", "mac.tail1234.ts.net", 8400),
        ("HTTPS://mac.tail1234.ts.net:8400", "mac.tail1234.ts.net", 8400),
        ("https://work-mac-2.tail-abc.ts.net", "work-mac-2.tail-abc.ts.net", 443),
        ("https://mac.tail1234.ts.net:65535", "mac.tail1234.ts.net", 65535),
    ])
    func accepts(input: String, host: String, port: Int) throws {
        let a = try HubAddress.parse(input)
        #expect(a.host == host)
        #expect(a.port == port)
    }

    @Test(arguments: [
        ("", HubAddressError.empty),
        ("   ", .empty),
        ("http://mac.tail1234.ts.net:8400", .notHTTPS),
        ("ftp://mac.tail1234.ts.net:8400", .notHTTPS),
        ("javascript:alert(1)", .notHTTPS),
        ("mac.tail1234.ts.net:8400", .notHTTPS),
        ("https://me:pw@mac.tail1234.ts.net:8400", .credentials),
        ("https://me@mac.tail1234.ts.net:8400", .credentials),
        ("https://mac.tail1234.ts.net:8400/api/state", .path),
        ("https://mac.tail1234.ts.net:8400//", .path),
        ("https://mac.tail1234.ts.net:8400/?", .path),
        ("https://mac.tail1234.ts.net:8400/?x=1", .path),
        ("https://mac.tail1234.ts.net:8400#a/w1", .path),
        ("https://mac.tail1234.ts.net:8400/#", .path),
        ("https://mac.tail1234.ts.net:0", .badPort),
        ("https://mac.tail1234.ts.net:99999", .badPort),
        ("https://mac.tail1234.ts.net:", .badPort),
        ("https://-mac.tail1234.ts.net:8400", .badHost),
        ("https://mac-.tail1234.ts.net:8400", .badHost),
        ("https://mac..ts.net:8400", .badHost),
        ("https://mac.tail1234.ts.net.:8400", .badHost),
        ("https://mac_1.tail1234.ts.net:8400", .badHost),
        ("https://mäc.tail1234.ts.net:8400", .badHost),
        ("https://mac.tail1234.ts.net :8400", .badHost),
        ("https://" + String(repeating: "a", count: 64) + ".tail1234.ts.net", .badHost),
        ("https://example.com:8400", .notTailnet),
        ("https://tail1234.ts.net:8400", .notTailnet),
        ("https://mac.tail1234.ts.net.evil.com:8400", .notTailnet),
        ("https://100.64.0.1:8400", .notTailnet),
    ])
    func refuses(input: String, error: HubAddressError) {
        #expect(throws: error) { try HubAddress.parse(input) }
    }

    @Test func parts() throws {
        let a = try HubAddress.parse("https://mac.tail1234.ts.net:8400")
        #expect(a.origin == "https://mac.tail1234.ts.net:8400")
        #expect(a.root.absoluteString == "https://mac.tail1234.ts.net:8400/")
        #expect(a.machine == "mac")
        #expect(a.tailnet == "tail1234.ts.net")
        let b = try HubAddress.parse("https://mac.tail1234.ts.net")
        #expect(b.origin == "https://mac.tail1234.ts.net")
        // The same hub with and without the port it has by default.
        #expect(try HubAddress.parse("https://mac.tail1234.ts.net:443") == b)
    }

    @Test func everyErrorHasAMessage() {
        let all: [HubAddressError] = [.empty, .notHagos, .notHTTPS, .credentials, .path, .badHost, .notTailnet, .badPort]
        for e in all { #expect(!e.message.isEmpty) }
    }
}
