import SwiftUI

/// The form for a new machine: a name, a size, and a card with what has a good
/// value already. The sheet and the setup both show it.
struct MachineDraftForm: View {
    @Binding var draft: MachineDraft
    /// The name is the first thing in the sheet. The setup has one already.
    var focusesName = true
    @Environment(AppModel.self) private var app
    @State private var locations: [String: [CloudLocation]] = [:]
    @FocusState private var nameFocused: Bool

    var body: some View {
        let store = app.store
        let accounts = store.accounts ?? []
        let account = accounts.first { $0.name == draft.provider }
        let kind = store.catalog?.provider(kind: account?.kind)
        VStack(alignment: .leading, spacing: 20) {
            PageSection("Name") {
                VStack(alignment: .leading, spacing: 6) {
                    TextField("dev", text: $draft.name)
                        .focused($nameFocused)
                        .salvoField()
                        .accessibilityLabel("Name")
                    if let problem = draft.nameProblem(existing: store.machines.map(\.name)) {
                        FieldProblem(text: problem)
                    }
                }
            }

            PageSection("Size") {
                SizePicker(
                    selection: $draft.size,
                    sizes: store.catalog?.sizes ?? [],
                    offers: store.sizes(provider: draft.provider, location: draft.location)?.sizes,
                    currency: kind?.currency,
                    error: store.sizeErrors[Store.sizesKey(provider: draft.provider, location: draft.location)]
                )
            }

            CardList {
                if accounts.count > 1 {
                    Row("Cloud") {
                        ValueMenu("Cloud", selection: $draft.provider, options: accounts.map(\.name)) { name in
                            accounts.first { $0.name == name }?.title ?? name
                        }
                    }
                }
                Row("Location", detail: "You cannot move a machine later.") {
                    let known = locations[draft.provider] ?? []
                    ValueMenu(name: "Location") {
                        LocationItems(locations: known, selection: $draft.location)
                    } label: {
                        Text(known.first { $0.id == draft.location }?.place ?? draft.location)
                    }
                }
                Row("Stops when idle") {
                    IdleRuleMenu(alwaysOn: $draft.alwaysOn, minutes: $draft.idleMinutes)
                }
            }

            PageSection("Tools") {
                ToolChips(selection: $draft.tools, catalog: store.catalog)
            }
        }
        .task(id: draft.provider) {
            guard !draft.provider.isEmpty, locations[draft.provider] == nil else { return }
            if let found = try? await store.cli.locations(account: draft.provider) {
                locations[draft.provider] = found
            }
        }
        .task(id: "\(draft.provider)|\(draft.location)") {
            await store.loadSizes(provider: draft.provider.nonEmpty, location: draft.location.nonEmpty)
        }
        .onChange(of: draft.provider) { _, provider in
            draft.location = accounts.first { $0.name == provider }?.location ?? ""
        }
        .onAppear { if focusesName { nameFocused = true } }
    }
}

extension CloudLocation {
    /// "Helsinki, FI", or the cloud's own name for a place without a city.
    var place: String {
        [city, country].compactMap { $0?.nonEmpty }.joined(separator: ", ").nonEmpty ?? id
    }
}

extension MachineDraft {
    /// A draft with the catalog's defaults.
    @MainActor
    static func fresh(store: Store, name: String = "") -> MachineDraft {
        var draft = MachineDraft()
        draft.name = name
        let account = store.accounts?.first
        draft.provider = account?.name ?? ""
        draft.location = account?.location ?? ""
        draft.tools = Set(store.catalog?.defaultTools ?? [])
        return draft
    }
}

struct NewMachineSheet: View {
    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var draft = MachineDraft()
    @State private var error: CLIError?
    @State private var working = false

    var body: some View {
        let store = app.store
        SheetFrame(title: "New machine") {
            VStack(alignment: .leading, spacing: 16) {
                MachineDraftForm(draft: $draft)
                if let error { Notice(error) }
            }
        } footer: {
            Spacer()
            Button("Cancel") { dismiss() }
                .buttonStyle(.salvo(.quiet))
                .keyboardShortcut(.cancelAction)
            Button("Create") { create(start: false) }
                .buttonStyle(.salvo(.quiet))
                .disabled(!canCreate)
                .help("Make it, and start it later. It costs nothing until it runs.")
            Button(working ? "Creating…" : "Create and Start") { create(start: true) }
                .buttonStyle(.salvo())
                .keyboardShortcut(.defaultAction)
                .disabled(!canCreate)
        }
        .frame(width: 540, height: 590)
        .task {
            await store.loadCatalog()
            await store.loadAccounts()
            if draft.provider.isEmpty {
                let name = draft.name.nonEmpty ?? Onboarding.freeName(among: store.machines.map(\.name))
                draft = .fresh(store: store, name: name)
            }
        }
    }

    private var canCreate: Bool {
        !working && draft.isReady(existing: app.store.machines.map(\.name)) && !draft.provider.isEmpty
    }

    private func create(start: Bool) {
        working = true
        error = nil
        let name = draft.name.trimmingCharacters(in: .whitespaces)
        Task {
            do {
                try await app.store.create(draft)
                app.selection = .machine(name)
                if start { app.store.start(name) }
                dismiss()
            } catch let failure {
                error = CLIError.from(failure)
            }
            working = false
        }
    }
}
