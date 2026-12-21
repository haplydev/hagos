import Foundation

nonisolated struct ShareError: LocalizedError {
    let message: String
    init(_ message: String) { self.message = message }
    var errorDescription: String? { message }
}

nonisolated struct RepoChoices: Decodable, Sendable {
    let repos: [String]
    let repo: String
    let reason: String
}

/// Only the reviewed text is sent for routing. Images go straight to
/// /api/start on the same hub, after the user confirms the destination.
nonisolated struct ShareClient: Sendable {
    let address: HubAddress
    var fetch: HubProbe.Fetch = NoRedirects.upload

    func choices(text: String) async throws -> RepoChoices {
        // An old address may now serve something else. Check it again
        // before sending any shared content, as the app does on reconnect.
        let probe = await HubProbe(fetch: fetch).probe(address)
        switch probe {
        case .hub: break
        case .legacy: throw ShareError("Update Hagos on the hub to use the share sheet.")
        default: throw ShareError(probe.message)
        }

        let data = try await post("api/route", body: ["text": text])
        guard let result = try? JSONDecoder().decode(RepoChoices.self, from: data),
              result.repo.isEmpty || result.repos.contains(result.repo) else {
            throw ShareError("The hub returned an invalid repo list. Check its address in Hagos.")
        }
        guard !result.repos.isEmpty else {
            throw ShareError("No repos available. Check hagos repos on the hub.")
        }
        return result
    }

    private struct Start: Encodable {
        struct Photo: Encodable { let data: Data }
        let text: String
        let repo: String
        let photos: [Photo]
    }

    func start(text: String, repo: String, images: [Data]) async throws {
        guard !repo.isEmpty, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
              images.count <= 6 else { throw ShareError("Check the task, repo and photos.") }
        let body = Start(text: text, repo: repo, photos: images.map(Start.Photo.init))
        let data = try await post("api/start", body: body)
        struct Job: Decodable { let id: String }
        guard let job = try? JSONDecoder().decode(Job.self, from: data), !job.id.isEmpty else {
            throw ShareError("Couldn’t confirm submission. Check Hagos before trying again.")
        }
    }

    private func post(_ path: String, body: some Encodable) async throws -> Data {
        let starting = path == "api/start"
        var request = URLRequest(url: address.root.appending(path: path))
        request.httpMethod = "POST"
        request.httpBody = try JSONEncoder().encode(body)
        request.httpShouldHandleCookies = false
        request.timeoutInterval = starting ? 90 : 12
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.setValue("application/json", forHTTPHeaderField: "Accept")

        let (data, response): (Data, HTTPURLResponse)
        do {
            (data, response) = try await fetch(request)
        } catch {
            var message = HubProbe.result(for: error).message
            if starting { message += " Check Hagos before trying again." }
            throw ShareError(message)
        }
        guard response.url == request.url else { throw ShareError("The hub address changed. Check it in Hagos.") }
        switch response.statusCode {
        case 200 where response.mimeType == "application/json":
            return data
        case 400:
            throw ShareError(plainText(String(decoding: data, as: UTF8.self), max: 240))
        case 401, 403:
            throw ShareError(ProbeResult.denied.message)
        case 404, 405:
            throw ShareError("Update Hagos on the hub to use the share sheet.")
        default:
            throw ShareError("Unexpected hub response (\(response.statusCode)). Check Hagos before trying again.")
        }
    }
}
