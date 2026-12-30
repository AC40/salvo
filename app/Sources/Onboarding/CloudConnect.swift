import Observation
import SwiftUI

/// Connecting a cloud account: choose the cloud, give the credentials, choose
/// the location. The setup and the Clouds page both use it.
@MainActor
@Observable
final class CloudConnect {
    let store: Store

    var kind: ProviderKindInfo?
    var values: [String: String] = [:]
    private(set) var isConnecting = false
    private(set) var error: CLIError?
    /// The account's name in Salvo, once it is connected.
    private(set) var account: String?
    private(set) var accountTitle: String?

    private(set) var locations: [CloudLocation] = []
    private(set) var locationsError: CLIError?
    var location = ""
    private(set) var isSavingLocation = false

    init(store: Store) {
        self.store = store
    }

    var providers: [ProviderKindInfo] {
        let all = store.catalog?.providers ?? []
        // A login that Salvo found on this computer comes first.
        return all.sorted { (detected(for: $0) != nil ? 0 : 1) < (detected(for: $1) != nil ? 0 : 1) }
    }

    func detected(for kind: ProviderKindInfo) -> DetectedLogin? {
        store.catalog?.detected?.first { $0.kind == kind.kind }
    }

    func choose(_ kind: ProviderKindInfo) {
        if self.kind?.kind != kind.kind { values = [:] }
        self.kind = kind
        error = nil
    }

    /// Puts a connected account in place without the CLI. For previews and snapshots.
    func seed(account: String, title: String?, locations: [CloudLocation], location: String, error: CLIError? = nil) {
        self.account = account
        accountTitle = title
        self.locations = locations
        self.location = location
        self.error = error
    }

    var canConnect: Bool {
        guard let kind, !isConnecting else { return false }
        return (kind.fields ?? []).allSatisfy { field in
            field.optional == true || !(values[field.key] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
    }

    /// Checks the credentials with the cloud and saves them. Returns true when it worked.
    func connect(useDetected: Bool = false) async -> Bool {
        guard let kind else { return false }
        isConnecting = true
        error = nil
        defer { isConnecting = false }
        do {
            let result: ProviderAddResult
            if useDetected {
                result = try await store.cli.addDetectedProvider(kind: kind.kind)
            } else {
                let fields = (kind.fields ?? []).map { field in
                    (key: field.key, value: (values[field.key] ?? "").trimmingCharacters(in: .whitespacesAndNewlines), secret: field.secret == true)
                }
                result = try await store.cli.addProvider(kind: kind.kind, fields: fields)
            }
            account = result.name ?? kind.kind
            accountTitle = result.account?.name
            location = result.location?.nonEmpty ?? kind.defaultLocation ?? ""
            // The secrets are saved. Do not keep them in memory.
            values = [:]
            await store.loadAccounts()
            return true
        } catch {
            self.error = CLIError.from(error)
            return false
        }
    }

    func loadLocations() async {
        guard let account else { return }
        do {
            locations = try await store.cli.locations(account: account)
            locationsError = nil
            if !locations.contains(where: { $0.id == location }), let first = locations.first {
                location = first.id
            }
        } catch {
            locationsError = CLIError.from(error)
        }
    }

    /// Reads the locations and takes one near the user, so that nobody has to
    /// choose. The cloud's default stays when it is on the user's side of the world.
    func useNearestLocation() async {
        await loadLocations()
        let nearest = Self.nearest(in: locations, preferred: location, timeZone: TimeZone.current.identifier)
        guard nearest != location else { return }
        location = nearest
        _ = await saveLocation()
    }

    /// `timeZone` is a name such as "Europe/Berlin".
    nonisolated static func nearest(in locations: [CloudLocation], preferred: String, timeZone: String) -> String {
        let groups = ["Europe": ["eu"], "Africa": ["africa", "eu"], "America": ["us"], "Asia": ["asia"], "Australia": ["oceania", "asia"], "Pacific": ["oceania", "asia"]]
        guard let area = timeZone.split(separator: "/").first, let near = groups[String(area)] else { return preferred }
        for group in near {
            let mine = locations.filter { $0.group == group }
            if mine.contains(where: { $0.id == preferred }) { return preferred }
            if let first = mine.first { return first.id }
        }
        return preferred
    }

    func saveLocation() async -> Bool {
        guard let account, !location.isEmpty else { return true }
        isSavingLocation = true
        defer { isSavingLocation = false }
        do {
            try await store.cli.setLocation(account: account, location: location)
            await store.loadAccounts()
            return true
        } catch {
            locationsError = CLIError.from(error)
            return false
        }
    }
}

/// The clouds as rows. A click on one is the choice: a cloud whose login is on
/// this Mac connects at once, the others ask for a key.
struct CloudList: View {
    let model: CloudConnect
    var choose: (ProviderKindInfo) -> Void

    var body: some View {
        VStack(spacing: Space.m) {
            if model.providers.isEmpty {
                if let error = model.store.catalogError {
                    Notice(error)
                } else {
                    CardList {
                        ForEach(0..<4, id: \.self) { _ in
                            Placeholder(width: 160).padding(.horizontal, 14).frame(height: 52)
                        }
                    }
                }
            } else {
                CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                    ForEach(model.providers) { provider in
                        Button { choose(provider) } label: { row(provider) }
                            .buttonStyle(RowButtonStyle())
                            .disabled(model.isConnecting)
                    }
                }
            }
            if let error = model.error { Notice(error) }
        }
    }

    private func row(_ provider: ProviderKindInfo) -> some View {
        let detected = model.detected(for: provider)
        let connecting = model.isConnecting && model.kind?.kind == provider.kind
        return Row(title: provider.displayTitle, detail: detected.map(Self.found) ?? Self.short(provider.tagline)) {
            BrandMark(id: provider.kind, size: 20)
        } trailing: {
            if connecting {
                ProgressView().controlSize(.small)
            } else if detected != nil {
                Text("Connect")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(.white)
                    .padding(.horizontal, 10)
                    .frame(height: 24)
                    .background(Color.accentFill, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
            } else {
                Image(systemName: "chevron.right")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(Color.inkTertiary)
            }
        }
        .frame(minHeight: 52)
        .accessibilityElement(children: .combine)
    }

    /// "the Azure CLI login (Company)" becomes "Signed in on this Mac: Azure CLI login".
    static func found(_ detected: DetectedLogin) -> String {
        guard var source = detected.source?.nonEmpty else { return "Signed in on this Mac" }
        if let paren = source.firstIndex(of: "(") { source = String(source[..<paren]) }
        source = source.trimmingCharacters(in: .whitespaces)
        if source.hasPrefix("the ") { source = String(source.dropFirst(4)) }
        return "Found on this Mac: \(source)"
    }

    /// The first sentence of a tagline.
    static func short(_ tagline: String?) -> String? {
        guard let tagline, let end = tagline.range(of: ". ") else { return tagline?.trimmingSuffix(".") }
        return String(tagline[..<end.lowerBound])
    }
}

/// The provider's setup steps, the button to its console, and its fields.
struct CredentialsForm: View {
    let model: CloudConnect
    var submit: () -> Void

    var body: some View {
        @Bindable var model = model
        if let kind = model.kind {
            VStack(alignment: .leading, spacing: 18) {
                if let steps = kind.setupSteps, !steps.isEmpty {
                    VStack(alignment: .leading, spacing: 7) {
                        ForEach(Array(steps.enumerated()), id: \.offset) { index, step in
                            HStack(alignment: .firstTextBaseline, spacing: 10) {
                                Text("\(index + 1)")
                                    .font(.system(size: 11, weight: .semibold))
                                    .monospacedDigit()
                                    .foregroundStyle(Color.inkSecondary)
                                    .frame(width: 18, height: 18)
                                    .background(Color.primary.opacity(0.07), in: Circle())
                                    .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 4.5 }
                                    .accessibilityHidden(true)
                                Text(cli: step)
                                    .font(.system(size: 13))
                                    .fixedSize(horizontal: false, vertical: true)
                                    .textSelection(.enabled)
                            }
                            .accessibilityElement(children: .combine)
                            .accessibilityLabel("Step \(index + 1): \(step)")
                        }
                    }
                }
                if let text = kind.setupUrl, let url = URL(string: text) {
                    Button {
                        NSWorkspace.shared.open(url)
                    } label: {
                        Label("Open \(url.host() ?? kind.displayTitle)", systemImage: "arrow.up.right")
                    }
                    .buttonStyle(.salvo(.quiet))
                }
                if let error = model.error { Notice(error, compact: true) }
                VStack(alignment: .leading, spacing: 14) {
                    ForEach(kind.fields ?? []) { field in
                        CredentialField(field: field, value: Binding(
                            get: { model.values[field.key] ?? "" },
                            set: { model.values[field.key] = $0 }
                        ), submit: submit)
                    }
                }
                if let where_ = model.store.catalog?.secretsWhere {
                    Label("Stays on this Mac, in \(where_).", systemImage: "lock.fill")
                        .font(.small)
                        .foregroundStyle(Color.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }
}

private struct CredentialField: View {
    let field: ProviderField
    @Binding var value: String
    var submit: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(field.label ?? field.key)
                    .font(.system(size: 13, weight: .medium))
                if field.optional == true {
                    Text("optional")
                        .font(.system(size: 11.5))
                        .foregroundStyle(Color.inkTertiary)
                }
            }
            if field.multiline == true {
                TextEditor(text: $value)
                    .font(.code)
                    .scrollContentBackground(.hidden)
                    .padding(6)
                    .frame(height: 88)
                    .background(Color.field, in: RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous))
                    .overlay(RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous).strokeBorder(Color.fieldLine, lineWidth: 1))
                    .accessibilityLabel(field.label ?? field.key)
            } else if field.secret == true {
                SecureField("", text: $value)
                    .salvoField(mono: true)
                    .onSubmit(submit)
                    .accessibilityLabel(field.label ?? field.key)
            } else {
                TextField("", text: $value)
                    .salvoField(mono: true)
                    .autocorrectionDisabled()
                    .onSubmit(submit)
                    .accessibilityLabel(field.label ?? field.key)
            }
            if let help = field.help?.nonEmpty {
                Text(cli: help)
                    .font(.system(size: 12))
                    .foregroundStyle(Color.inkSecondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
        }
    }
}

/// The location of new machines in an account, as one value.
struct LocationRow: View {
    let model: CloudConnect

    var body: some View {
        @Bindable var model = model
        VStack(alignment: .leading, spacing: Space.m) {
            CardList {
                Row("Location of new machines") {
                    if model.locations.isEmpty, model.locationsError == nil {
                        Placeholder(width: 110)
                    } else {
                        ValueMenu(name: "Location") {
                            LocationItems(locations: model.locations, selection: $model.location)
                        } label: {
                            Text(model.locations.first { $0.id == model.location }?.place ?? model.location)
                        }
                    }
                }
            }
            if let error = model.locationsError { Notice(error) }
        }
    }
}

/// The locations in a menu, by part of the world.
struct LocationItems: View {
    var locations: [CloudLocation]
    @Binding var selection: String

    var body: some View {
        let groups = Dictionary(grouping: locations) { $0.group ?? "" }
        ForEach(groups.keys.sorted(), id: \.self) { group in
            Picker(Self.title(group), selection: $selection) {
                ForEach(groups[group] ?? []) { Text($0.label).tag($0.id) }
            }
            .pickerStyle(.inline)
        }
    }

    static func title(_ group: String) -> String {
        switch group.lowercased() {
        case "eu": return "Europe"
        case "us": return "North America"
        case "ap", "asia": return "Asia and Pacific"
        case "oceania": return "Oceania"
        case "sa", "southamerica": return "South America"
        case "me": return "Middle East"
        case "af", "africa": return "Africa"
        default: return group.prefix(1).uppercased() + group.dropFirst()
        }
    }
}

/// "Connect a cloud" on the Clouds page.
struct ConnectCloudSheet: View {
    private enum Stage { case cloud, key, location }

    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var model: CloudConnect?
    @State private var stage = Stage.cloud

    var body: some View {
        SheetFrame(title: title) {
            if let model {
                switch stage {
                case .cloud: CloudList(model: model, choose: choose)
                case .key: CredentialsForm(model: model) { connect(useDetected: false) }
                case .location: LocationRow(model: model)
                }
            }
        } footer: {
            if stage == .key {
                Button("Back") { stage = .cloud }.buttonStyle(.salvo(.quiet))
            }
            Spacer()
            if stage != .location {
                Button("Cancel") { dismiss() }
                    .buttonStyle(.salvo(.quiet))
                    .keyboardShortcut(.cancelAction)
            }
            if stage == .key {
                Button(model?.isConnecting == true ? "Checking…" : "Connect") { connect(useDetected: false) }
                    .buttonStyle(.salvo())
                    .keyboardShortcut(.defaultAction)
                    .disabled(model?.canConnect != true)
            } else if stage == .location {
                Button("Done") {
                    Task { if await model?.saveLocation() == true { dismiss() } }
                }
                .buttonStyle(.salvo())
                .keyboardShortcut(.defaultAction)
                .disabled(model?.isSavingLocation == true)
            }
        }
        // No animation between the stages: the sheet's window takes its new size
        // at once, so an animated ground and content would trail behind it.
        .frame(width: 500, height: stage == .key ? 520 : 380)
        .task {
            if model == nil { model = CloudConnect(store: app.store) }
            await app.store.loadCatalog()
        }
    }

    private var title: String {
        let name = model?.kind?.displayTitle ?? "a cloud"
        switch stage {
        case .cloud: return "Connect a cloud"
        case .key: return "Connect \(name)"
        case .location: return "\(name) is connected"
        }
    }

    private func choose(_ cloud: ProviderKindInfo) {
        model?.choose(cloud)
        if model?.detected(for: cloud) != nil { connect(useDetected: true) } else { stage = .key }
    }

    private func connect(useDetected: Bool) {
        guard let model else { return }
        Task {
            if await model.connect(useDetected: useDetected) {
                stage = .location
                await model.useNearestLocation()
            } else if useDetected {
                // The login on this Mac did not work. The key is the other way.
                stage = .key
            }
        }
    }
}
