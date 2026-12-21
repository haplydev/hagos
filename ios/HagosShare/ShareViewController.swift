import SwiftUI
import UIKit

final class ShareViewController: UIViewController {
    override func viewDidLoad() {
        super.viewDidLoad()
        guard let context = extensionContext else { return }
        let sheet = ShareSheet(items: context.inputItems.compactMap { $0 as? NSExtensionItem },
                               hubs: ShareHub.load()) { sent in
            if sent {
                context.completeRequest(returningItems: nil)
            } else {
                context.cancelRequest(withError: CocoaError(.userCancelled))
            }
        }
        let host = UIHostingController(rootView: sheet)
        addChild(host)
        host.view.frame = view.bounds
        host.view.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        view.addSubview(host.view)
        host.didMove(toParent: self)
        preferredContentSize = CGSize(width: 500, height: 560)
    }
}

private struct ShareSheet: View {
    let items: [NSExtensionItem]
    let hubs: [ShareHub]
    let finish: (Bool) -> Void

    @FocusState private var editing: Bool
    @State private var input: ShareInput?
    @State private var selected = 0
    @State private var text = ""
    @State private var choices: RepoChoices?
    @State private var repo = ""
    @State private var busy = false
    @State private var problem: String?

    private var task: String { text.trimmingCharacters(in: .whitespacesAndNewlines) }

    var body: some View {
        NavigationStack {
            Form {
                if let problem {
                    Text(problem).foregroundStyle(.red)
                }
                if hubs.isEmpty {
                    Text("Open Hagos and connect to a hub before sharing.")
                } else if let input {
                    compose(input)
                } else if problem == nil {
                    ProgressView("Preparing…")
                }
            }
            .disabled(busy)
            .navigationTitle("New work")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { finish(false) }.disabled(busy)
                }
                ToolbarItem(placement: .confirmationAction) {
                    if busy {
                        ProgressView()
                    } else if input != nil && choices == nil {
                        Button("Find repo") { findRepo() }
                            .disabled(task.isEmpty)
                    }
                }
            }
        }
        .interactiveDismissDisabled(busy)
        .task {
            guard !hubs.isEmpty, input == nil else { return }
            do {
                let value = try await ShareInput.read(items)
                text = value.text
                input = value
            } catch {
                problem = error.localizedDescription
            }
        }
    }

    @ViewBuilder private func compose(_ input: ShareInput) -> some View {
        Section {
            Picker("Hub", selection: $selected) {
                ForEach(hubs.indices, id: \.self) { index in
                    Text(hubs[index].name).tag(index)
                }
            }
            .onChange(of: selected) { resetRepo() }
            Text(hubs[selected].address.origin).font(.footnote).foregroundStyle(.secondary)
        }
        if let choices {
            Section {
                Picker("Repo", selection: $repo) {
                    Text("Choose a repo").tag("")
                    ForEach(choices.repos, id: \.self) { Text($0).tag($0) }
                }
                .pickerStyle(.navigationLink)
                Button("Start") { start(input, in: choices) }
                    .disabled(repo.isEmpty)
            } footer: {
                if repo == choices.repo && !choices.reason.isEmpty { Text(choices.reason) }
            }
        }
        Section("Task") {
            if !input.photos.isEmpty {
                ScrollView(.horizontal) {
                    HStack {
                        ForEach(input.photos.indices, id: \.self) { index in
                            Image(decorative: input.photos[index].preview, scale: 1)
                                .resizable().scaledToFit().frame(height: 80)
                        }
                    }
                }
            }
            TextField("What should the agent do?", text: $text, axis: .vertical)
                .lineLimit(3...8)
                .focused($editing)
                .onChange(of: text) { resetRepo() }
        }
        if choices == nil {
            Text("Find repo sends the task text to this hub. Photos stay here until you tap Start.")
                .font(.footnote).foregroundStyle(.secondary)
        }
    }

    private func resetRepo() {
        choices = nil
        repo = ""
        problem = nil
    }

    private func send(_ action: @escaping @MainActor (ShareClient) async throws -> Void) {
        guard !busy else { return }
        editing = false
        busy = true
        problem = nil
        let hub = hubs[selected]
        Task {
            do {
                guard ShareHub.load().contains(hub) else {
                    throw ShareError("The hub list changed. Cancel and share again.")
                }
                try await action(ShareClient(address: hub.address))
            } catch {
                problem = error.localizedDescription
                busy = false
            }
        }
    }

    private func findRepo() {
        let text = task
        send { client in
            let result = try await client.choices(text: text)
            busy = false
            guard text == task, client.address == hubs[selected].address else { return }
            choices = result
            repo = result.repo
        }
    }

    private func start(_ input: ShareInput, in options: RepoChoices) {
        let destination = repo
        let text = task
        guard options.repos.contains(destination) else { return }
        send { client in
            try await client.start(text: text, repo: destination, images: input.photos.map(\.jpeg))
            finish(true)
        }
    }
}
