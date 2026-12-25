import Observation
import SwiftUI

/// Adding a server that the user has already: `salvo add`. First the form
/// (which host, which name, which tools), then the steps, then the logins
/// that are still open.
@MainActor
@Observable
final class AddServerFlow {
    enum Phase: Equatable {
        case form, adding, added, logins
    }

    /// The choice of tools, in the words of the form.
    enum ToolChoice: Hashable {
        /// Omit `--tools`: the CLI keeps what is there and adds the usual ones.
        case usual
        case chosen
        /// `--watch-only`: no agent, no tools, no sudo.
        case none
    }

    let store: Store
    var phase: Phase = .form
    var draft = AddServerDraft()
    var toolChoice: ToolChoice = .usual
    var chosenTools: Set<String> = []
    /// The hosts of the SSH config; nil while Salvo reads them.
    var hosts: [AddHost]?
    private(set) var hostsError: CLIError?
    /// The user typed a name. The host then no longer changes it.
    private(set) var nameEdited = false
    private(set) var progress: OperationProgress?
    private(set) var error: CLIError?
    private(set) var result: UpResult?
    var login: LoginSession?

    @ObservationIgnored private var task: Task<Void, Never>?

    init(store: Store) {
        self.store = store
    }

    var machineName: String { draft.machineName }
    var needLogin: [String] { result?.needLogin ?? progress?.needLogin ?? [] }
    var isAdding: Bool { phase == .adding && progress?.isRunning != false && error == nil }

    /// The names that the new server cannot have. Adding the same host again
    /// under its own name is fine: the CLI then connects to it again.
    var takenNames: [String] {
        store.machines
            .filter { !($0.existing && $0.config?.existing?.sshHost == draft.trimmedHost) }
            .map(\.name)
    }

    var canAdd: Bool {
        draft.isReady(existing: takenNames) && !isAdding
    }

    func loadHosts() async {
        do {
            hosts = try await store.loadAddHosts()
            hostsError = nil
        } catch {
            hosts = []
            hostsError = CLIError.from(error)
        }
    }

    /// A host from the list. Its suggested name comes with it.
    func choose(_ host: AddHost) {
        guard !host.isAdded else { return }
        draft.host = host.host
        if !nameEdited { draft.name = host.name?.nonEmpty ?? AddServerDraft.suggestedName(for: host.host) }
    }

    /// The user typed into the host field.
    func hostChanged() {
        guard !nameEdited else { return }
        let host = draft.trimmedHost
        let known = hosts?.first { $0.host == host }
        draft.name = host.isEmpty ? "" : known?.name?.nonEmpty ?? AddServerDraft.suggestedName(for: host)
    }

    /// The user typed a name. An empty field lets the host choose again.
    func setName(_ name: String) {
        draft.name = name
        nameEdited = !draft.machineName.isEmpty
    }

    func add() {
        guard canAdd else { return }
        switch toolChoice {
        case .usual: draft.tools = .usual
        case .none: draft.tools = .none
        case .chosen: draft.tools = .chosen(chosenTools)
        }
        error = nil
        result = nil
        progress = nil
        phase = .adding
        let draft = draft
        task = Task { [weak self] in
            guard let self else { return }
            do {
                let result = try await self.store.add(draft) { [weak self] progress in
                    self?.progress = progress
                }
                self.result = result
                self.phase = .added
            } catch {
                let failure = CLIError.from(error)
                if failure.isCancellation {
                    self.phase = .form
                } else {
                    self.error = failure
                }
            }
        }
    }

    func cancel() {
        task?.cancel()
        login?.cancel()
    }

    /// Back to the form after a failure, with everything as it was.
    func edit() {
        error = nil
        progress = nil
        phase = .form
    }

    func signIn() {
        phase = .logins
        let session = LoginSession(machine: machineName)
        login = session
        session.start(cli: store.cli) { [weak self] in
            guard let self else { return }
            await self.store.refreshStatus(self.machineName)
        }
    }

    /// Puts the flow into a state without the CLI. For snapshots.
    func preview(phase: Phase, progress: OperationProgress? = nil, error: CLIError? = nil, result: UpResult? = nil) {
        self.phase = phase
        self.progress = progress
        self.error = error
        self.result = result
    }

    /// A command in a hint, on its own indented line, such as the sudo line
    /// that the user must run on the server. Returns the text before it and
    /// the command.
    nonisolated static func splitCommand(in hint: String) -> (text: String, command: String?) {
        let lines = hint.components(separatedBy: "\n")
        guard let index = lines.lastIndex(where: { $0.hasPrefix("  ") && !$0.trimmingCharacters(in: .whitespaces).isEmpty }) else {
            return (hint, nil)
        }
        let command = lines[index].trimmingCharacters(in: .whitespaces)
        var rest = lines
        rest.remove(at: index)
        return (rest.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines), command)
    }
}

/// The sheet of the main window for `salvo add`.
struct AddServerSheet: View {
    static let size = CGSize(width: 500, height: 540)

    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    @State private var flow: AddServerFlow?

    var body: some View {
        Group {
            if let flow {
                AddServerContent(flow: flow, close: close)
            } else {
                Color.dialog
            }
        }
        .frame(width: Self.size.width, height: Self.size.height)
        .task {
            guard flow == nil else { return }
            let flow = AddServerFlow(store: app.store)
            self.flow = flow
            await app.store.loadCatalog()
            await flow.loadHosts()
        }
        .onDisappear { flow?.cancel() }
    }

    private func close() {
        if let flow, flow.phase == .added || flow.phase == .logins {
            app.selection = .machine(flow.machineName)
        }
        dismiss()
    }
}

struct AddServerContent: View {
    let flow: AddServerFlow
    var close: () -> Void
    @Environment(AppModel.self) private var app

    var body: some View {
        SheetFrame(title: title, detail: detail) {
            switch flow.phase {
            case .form: AddServerForm(flow: flow)
            case .adding, .added: AddServerProgress(flow: flow)
            case .logins: if let session = flow.login { LoginFlowView(session: session) }
            }
        } footer: {
            footer
        }
        .animation(.salvo, value: flow.phase)
    }

    private var title: String {
        switch flow.phase {
        case .form: return "Add an existing server"
        case .adding: return flow.error == nil ? "Adding \(flow.machineName)" : "\(flow.machineName) was not added"
        case .added: return "\(flow.machineName) is added"
        case .logins: return "Sign in on \(flow.machineName)"
        }
    }

    private var detail: String? {
        switch flow.phase {
        case .form: return "Any Linux server that you reach over SSH. Salvo never deletes it."
        case .adding: return flow.error == nil ? "This takes about a minute." : nil
        case .added: return app.store.machine(flow.machineName)?.serverPlace ?? flow.result?.machine?.serverPlace
        case .logins: return nil
        }
    }

    @ViewBuilder
    private var footer: some View {
        Spacer()
        switch flow.phase {
        case .form:
            Button("Cancel", action: close)
                .buttonStyle(.salvo(.quiet))
                .keyboardShortcut(.cancelAction)
            Button("Add Server") { flow.add() }
                .buttonStyle(.salvo())
                .keyboardShortcut(.defaultAction)
                .disabled(!flow.canAdd)
        case .adding:
            if flow.error != nil {
                Button("Close", action: close).buttonStyle(.salvo(.quiet))
                Button("Back") { flow.edit() }.buttonStyle(.salvo(.quiet))
                Button("Try Again") { flow.add() }
                    .buttonStyle(.salvo())
                    .keyboardShortcut(.defaultAction)
                    .disabled(!flow.canAdd)
            } else {
                Button("Cancel") { flow.cancel() }
                    .buttonStyle(.salvo(.quiet))
                    .keyboardShortcut(.cancelAction)
            }
        case .added:
            Button("Done", action: close)
                .buttonStyle(.salvo())
                .keyboardShortcut(.defaultAction)
        case .logins:
            if flow.login?.finished == true {
                Button("Done", action: close)
                    .buttonStyle(.salvo())
                    .keyboardShortcut(.defaultAction)
            } else {
                Button("Sign In Later") {
                    flow.login?.cancel()
                    close()
                }
                .buttonStyle(.salvo(.quiet))
                .keyboardShortcut(.cancelAction)
            }
        }
    }
}

// MARK: - Form

private struct AddServerForm: View {
    let flow: AddServerFlow
    @Environment(AppModel.self) private var app
    @FocusState private var hostFocused: Bool
    /// The server is not in the list: the user types its address.
    @State private var typing = false

    var body: some View {
        @Bindable var flow = flow
        VStack(alignment: .leading, spacing: 20) {
            PageSection("Server") {
                hostList
                if typing || flow.hosts?.isEmpty == true || flow.hostsError != nil {
                    TextField("user@server", text: $flow.draft.host)
                        .focused($hostFocused)
                        .salvoField(mono: true)
                        .onChange(of: flow.draft.host) { _, _ in if hostFocused { flow.hostChanged() } }
                        .accessibilityLabel("SSH host")
                        .transition(.opacity)
                }
                if let problem = flow.draft.hostProblem { FieldProblem(text: problem) }
            }

            PageSection("Tools") {
                ChoiceBar("Tools", selection: $flow.toolChoice, options: [.usual, .chosen, .none], wide: true) { choice in
                    switch choice {
                    case .usual: return "The usual ones"
                    case .chosen: return "Choose"
                    case .none: return "None, only watch"
                    }
                }
                Text(cli: flow.toolChoice == .none
                    ? "Installs nothing. Tells you when the server or a service goes down."
                    : "Keeps what is there. Your account on it needs `sudo` without a password.")
                    .font(.small)
                    .foregroundStyle(Color.inkSecondary)
                    .fixedSize(horizontal: false, vertical: true)
                if flow.toolChoice == .chosen {
                    ToolChips(selection: $flow.chosenTools, catalog: app.store.catalog)
                        .padding(.top, 4)
                        .transition(.opacity)
                }
            }

            if !flow.draft.trimmedHost.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    CardList {
                        Row("Name in Salvo") {
                            TextField("lab", text: Binding(get: { flow.draft.name }, set: { flow.setName($0) }))
                                .salvoField()
                                .frame(width: 200)
                                .accessibilityLabel("Name")
                        }
                    }
                    if let problem = MachineDraft(name: flow.draft.name).nameProblem(existing: flow.takenNames) {
                        FieldProblem(text: problem)
                    }
                }
                .transition(.opacity)
            }
        }
        .animation(.salvo, value: flow.toolChoice)
        .onChange(of: flow.toolChoice) { _, choice in
            if choice == .chosen, flow.chosenTools.isEmpty {
                flow.chosenTools = Set(app.store.catalog?.defaultTools ?? [])
            }
        }
    }

    @ViewBuilder
    private var hostList: some View {
        if let hosts = flow.hosts {
            if let error = flow.hostsError {
                Notice(kind: .warning, message: error.message, hint: error.hint, compact: true)
            } else if !hosts.isEmpty {
                // The hosts of the SSH config. Those that Salvo has go last.
                let ordered = hosts.filter { !$0.isAdded } + hosts.filter(\.isAdded)
                CardList {
                    ForEach(ordered) { host in
                        HostRow(host: host, selected: !typing && flow.draft.trimmedHost == host.host) {
                            typing = false
                            flow.choose(host)
                        }
                    }
                    Button {
                        guard !typing else { return }
                        withAnimation(.salvo) { typing = true }
                        flow.draft.host = ""
                        flow.hostChanged()
                        hostFocused = true
                    } label: {
                        HStack {
                            Text("Another server…").font(.strong)
                            Spacer(minLength: 0)
                            ChoiceMark(isOn: typing)
                        }
                        .padding(.horizontal, 14)
                        .frame(height: 40)
                    }
                    .buttonStyle(RowButtonStyle())
                }
            }
        } else {
            CardList {
                ForEach(0..<3, id: \.self) { _ in
                    Placeholder(width: 180).padding(.horizontal, 14).frame(height: 44)
                }
            }
            .accessibilityLabel("Reading your SSH config")
        }
    }
}

/// One host of the SSH config: its name, where it goes, and whether Salvo
/// has it already.
private struct HostRow: View {
    let host: AddHost
    let selected: Bool
    let choose: () -> Void

    var body: some View {
        Button(action: choose) {
            HStack(spacing: 10) {
                Text(host.host)
                    .font(.strong)
                Text(host.target)
                    .font(.system(size: 11.5, design: .monospaced))
                    .foregroundStyle(Color.inkSecondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                Spacer(minLength: 8)
                if let machine = host.machine {
                    Text(machine == host.host ? "Added" : "Added as \(machine)")
                        .font(.small)
                        .foregroundStyle(Color.inkSecondary)
                } else {
                    ChoiceMark(isOn: selected)
                }
            }
            .padding(.horizontal, 14)
            .frame(height: 40)
            .opacity(host.isAdded ? 0.55 : 1)
        }
        .buttonStyle(RowButtonStyle())
        .disabled(host.isAdded)
        .accessibilityLabel("\(host.host), \(host.target)\(host.machine.map { ", added as \($0)" } ?? "")")
        .accessibilityAddTraits(selected ? [.isSelected] : [])
    }
}

// MARK: - Progress

private struct AddServerProgress: View {
    let flow: AddServerFlow
    @Environment(AppModel.self) private var app

    var body: some View {
        VStack(alignment: .leading, spacing: Space.l) {
            if let error = flow.error {
                FailureNotice(error: error)
            } else if let progress = flow.progress {
                Card { ProgressBlock(progress: progress) }
            } else {
                Working("Logging in with your SSH config…")
            }
            if flow.phase == .added, !flow.needLogin.isEmpty {
                let names = ListFormatter.localizedString(byJoining: flow.needLogin.map { app.toolTitle($0) })
                Notice(
                    kind: .warning,
                    message: "\(names) \(flow.needLogin.count == 1 ? "needs" : "need") a sign-in",
                    inline: true
                ) {
                    Button("Sign In") { flow.signIn() }.buttonStyle(.salvo(.quiet, .small))
                }
            }
        }
    }
}

/// The CLI's error, with a command that the user must run on the server set
/// apart, to select or copy.
private struct FailureNotice: View {
    let error: CLIError

    var body: some View {
        let parts = AddServerFlow.splitCommand(in: error.hint)
        Notice(kind: .error, message: error.message, hint: parts.text) {
            if let command = parts.command {
                HStack(alignment: .center, spacing: 8) {
                    Text(command)
                        .font(.code)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    CopyButton(text: command, label: "Copy the command")
                }
                .padding(.horizontal, 10)
                .padding(.vertical, 7)
                .background(Color.surface, in: RoundedRectangle(cornerRadius: Metrics.controlCorner, style: .continuous))
            }
        }
    }
}
