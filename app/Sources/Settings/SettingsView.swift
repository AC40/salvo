import AppKit
import SwiftUI

/// The settings: one page in the same language as the rest of the app. A
/// section has a title and one card. A row in the card says what the setting
/// is, has one line about it, and holds its control at the right.
struct SettingsView: View {
    static let width: CGFloat = 540
    private static let about = "about"

    /// Gets the height of the page, at first and when it changes. The window
    /// uses it to be as tall as the page.
    var onHeight: (CGFloat) -> Void = { _ in }

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: Space.xl) {
                    OpenSection()
                    GeneralSection()
                    CommandLineSection()
                    AboutSection()
                        .id(Self.about)
                }
                .padding(.horizontal, 24)
                .padding(.top, 12)
                .padding(.bottom, 24)
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { onHeight($0) }
            }
            .scrollBounceBehavior(.basedOnSize)
            .onReceive(NotificationCenter.default.publisher(for: .showAboutPane)) { _ in
                proxy.scrollTo(Self.about, anchor: .bottom)
            }
        }
        .frame(width: Self.width)
        .salvoGround()
    }
}

// MARK: - Parts

/// "/Users/you/.local/bin/salvo" as "~/.local/bin/salvo".
private func tildePath(_ path: String) -> String {
    (path as NSString).abbreviatingWithTildeInPath
}

/// "the system keychain" as "The system keychain", when it stands alone.
private func capitalized(_ text: String) -> String {
    text.prefix(1).uppercased() + text.dropFirst()
}

/// Chooses one of the installed apps, or Automatic. Apps that are not on this
/// Mac do not show. A choice that was removed later stays in the list, so
/// that the control tells the truth.
private struct AppPicker<App: OpenableApp>: View {
    var label: String
    @Binding var selection: App?

    var body: some View {
        let automatic = App.mostUsed
        let installed = App.installed
        let shown = selection ?? automatic
        ValueMenu(name: label) {
            Picker(label, selection: $selection) {
                item(automatic.map { "Automatic (\($0.title))" } ?? "Automatic", at: automatic?.url)
                    .tag(App?.none)
                ForEach(installed) { app in
                    item(app.title, at: app.url)
                        .tag(App?.some(app))
                }
                if let selection, !installed.contains(selection) {
                    Text("\(selection.title) (not installed)")
                        .tag(App?.some(selection))
                }
            }
            .pickerStyle(.inline)
            .labelsHidden()
        } label: {
            HStack(spacing: 6) {
                if let url = shown?.url {
                    Image(nsImage: SmallIcon.app(at: url, points: 16))
                }
                Text(selection == nil ? "Automatic (\(shown?.title ?? "none"))" : shown?.title ?? "None")
            }
        }
        .help(selection == nil ? "The app that you use most" : "")
    }

    @ViewBuilder
    private func item(_ title: String, at url: URL?) -> some View {
        if let url {
            Label {
                Text(title)
            } icon: {
                Image(nsImage: SmallIcon.app(at: url, points: 18))
            }
        } else {
            Text(title)
        }
    }
}

// MARK: - Apps

private struct OpenSection: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        @Bindable var preferences = app.preferences
        PageSection("Apps") {
            CardList {
                Row("Open machines in") {
                    ChoiceBar("Open machines in", selection: $preferences.openWith, options: OpenTarget.allCases) { $0.title }
                }
                Row("Terminal") { AppPicker(label: "Terminal", selection: $preferences.terminalChoice) }
                Row("Editor") { AppPicker(label: "Editor", selection: $preferences.editorChoice) }
            }
        }
    }
}

// MARK: - General

private struct GeneralSection: View {
    @Environment(AppModel.self) private var app
    @State private var launchAtLogin = false
    @State private var launchError: String?
    @State private var showsTax = false
    @State private var taxText = ""
    @State private var taxError: CLIError?
    @FocusState private var taxFocused: Bool
    @State private var command = ""
    @State private var testing = false
    @State private var commandError: CLIError?
    @FocusState private var commandFocused: Bool

    var body: some View {
        @Bindable var preferences = app.preferences
        PageSection("General") {
            CardList {
                Row("Open Salvo at login") {
                    RowSwitch(label: "Open Salvo at login", isOn: Binding(get: { launchAtLogin }, set: { setLaunchAtLogin($0) }))
                }
                Row("Notifications", detail: "A start or stop, an open sign-in, a server that is down.") {
                    RowSwitch(label: "Notifications", isOn: $preferences.notifications)
                }
                Row("Command for alerts", detail: "For example, to reach your phone.") {
                    HStack(spacing: 8) {
                        TextField("None", text: $command)
                            .focused($commandFocused)
                            .salvoField(mono: true)
                            .frame(width: 160)
                            .onSubmit { Task { await saveCommand() } }
                            .onChange(of: commandFocused) { _, focused in if !focused { Task { await saveCommand() } } }
                            .help("It finds the words in $SALVO_ALERT_TITLE and $SALVO_ALERT_TEXT.")
                            .accessibilityLabel("Command for alerts")
                        Button(testing ? "Testing…" : "Test") { test() }
                            .buttonStyle(.salvo(.quiet, .small))
                            .disabled(testing)
                            .help("Send a test alert: a notification, and the command")
                    }
                }
                Row("Prices with tax") {
                    HStack(spacing: 10) {
                        if showsTax {
                            HStack(spacing: 4) {
                                TextField("Tax", text: $taxText)
                                    .multilineTextAlignment(.trailing)
                                    .monospacedDigit()
                                    .focused($taxFocused)
                                    .salvoField()
                                    .frame(width: 50)
                                    .onSubmit { commitTax() }
                                    .onChange(of: taxFocused) { _, focused in if !focused { commitTax() } }
                                    .accessibilityLabel("Tax in percent")
                                Text("%")
                                    .font(.system(size: 12))
                                    .foregroundStyle(Color.inkSecondary)
                            }
                            .transition(.opacity)
                        }
                        RowSwitch(label: "Show prices with tax", isOn: $showsTax)
                            .onChange(of: showsTax) { _, on in
                                if !on {
                                    saveTax(0)
                                } else if (Double(taxText) ?? 0) <= 0 {
                                    taxText = "19"
                                    saveTax(19)
                                }
                            }
                    }
                    .animation(.salvo, value: showsTax)
                }
                }
            if let launchError {
                Notice(kind: .error, message: launchError, compact: true)
            }
            if let taxError {
                Notice(taxError, compact: true)
            }
            if let commandError {
                Notice(commandError, compact: true)
            }
        }
        .task {
            launchAtLogin = await LaunchAtLogin.current()
            await app.store.loadSettings()
            syncTax()
        }
        .onChange(of: app.store.settings?.taxPercent) { syncTax() }
        .onChange(of: app.store.settings?.notifyCommand, initial: true) { _, new in
            if !commandFocused { command = new ?? "" }
        }
    }

    private func setLaunchAtLogin(_ on: Bool) {
        do {
            try LaunchAtLogin.set(on)
            launchAtLogin = on
            launchError = nil
        } catch {
            launchError = error.localizedDescription
        }
    }

    private func saveCommand() async {
        let value = command.trimmingCharacters(in: .whitespaces)
        guard value != (app.store.settings?.notifyCommand ?? "") else { return }
        do {
            try await app.store.setNotifyCommand(value)
            commandError = nil
        } catch {
            commandError = CLIError.from(error)
        }
    }

    private func test() {
        testing = true
        commandError = nil
        Task {
            await saveCommand()
            do {
                try await app.store.cli.testAlert()
            } catch {
                commandError = CLIError.from(error)
            }
            testing = false
        }
    }

    private func syncTax() {
        guard !taxFocused else { return }
        let percent = app.store.settings?.taxPercent ?? 0
        showsTax = percent > 0
        taxText = percent > 0 ? Format.gb(percent) : ""
    }

    private func commitTax() {
        guard showsTax else { return }
        let cleaned = taxText.replacingOccurrences(of: ",", with: ".").trimmingCharacters(in: .whitespaces)
        guard let percent = Double(cleaned), percent >= 0, percent < 100 else {
            taxError = CLIError(message: "Type a number between 0 and 100.")
            return
        }
        saveTax(percent)
    }

    private func saveTax(_ percent: Double) {
        guard percent != (app.store.settings?.taxPercent ?? 0) else { return }
        Task {
            do {
                try await app.store.setTaxPercent(percent)
                taxError = nil
            } catch {
                taxError = CLIError.from(error)
            }
        }
    }
}

// MARK: - Command line

private struct CommandLineSection: View {
    @Environment(AppModel.self) private var app
    @State private var state: CLIInstaller.State?
    @State private var error: CLIError?
    @State private var sshOn = false
    @State private var skillOn = false
    @State private var skillAgents: [String] = []
    @State private var working = false

    var body: some View {
        PageSection("On this Mac") {
            CardList {
                Row("The `salvo` command", detail: stateText, selectable: true) {
                    switch state {
                    case .installed:
                        Button("Remove") { uninstall() }.buttonStyle(.salvo(.quiet, .small))
                    case .other:
                        Button("Use the App's") { install(replace: true) }.buttonStyle(.salvo(.quiet, .small))
                    case .missing:
                        Button("Install") { install(replace: false) }.buttonStyle(.salvo(.quiet, .small))
                    case .noFolder, nil:
                        EmptyView()
                    }
                }
                Row("Make `ssh <machine>` work", detail: "Adds one line to `~/.ssh/config`. Editors then find your machines.") {
                    RowSwitch(label: "Make ssh <machine> work", isOn: Binding(get: { sshOn }, set: { setSSH($0) }))
                        .disabled(working)
                }
                Row(
                    "Teach coding agents to use Salvo",
                    detail: skillAgents.isEmpty
                        ? "Installs a skill for Claude Code and Codex."
                        : "Installed for \(ListFormatter.localizedString(byJoining: skillAgents))."
                ) {
                    RowSwitch(label: "Teach coding agents to use Salvo", isOn: Binding(get: { skillOn }, set: { setSkill($0) }))
                        .disabled(working)
                }
            }
            if let error {
                Notice(error, compact: true)
            }
        }
        .task {
            refreshState()
            await app.store.loadCatalog(force: true)
            sshOn = app.store.catalog?.sshIncluded ?? false
            skillOn = app.store.catalog?.skillInstalled ?? false
        }
    }

    private var stateText: String {
        switch state {
        case .installed(let path): return "`\(tildePath(path))`"
        case .missing(let target): return "Puts it at `\(tildePath(target))`."
        case .other(let path): return "A separate copy is at `\(tildePath(path))`. It does not update with the app."
        case .noFolder: return "Salvo found no folder on your PATH that it can write to."
        case nil: return app.cliURL == nil ? "The salvo program is missing from the app." : "Looking…"
        }
    }

    private func refreshState() {
        guard let cli = app.cliURL else { return }
        state = CLIInstaller.state(cli: cli)
    }

    private func install(replace: Bool) {
        guard let cli = app.cliURL else { return }
        do {
            try CLIInstaller.install(cli: cli, replace: replace)
            error = nil
        } catch let failure {
            error = CLIError.from(failure)
        }
        refreshState()
    }

    private func uninstall() {
        guard let cli = app.cliURL else { return }
        do {
            try CLIInstaller.uninstall(cli: cli)
            error = nil
        } catch let failure {
            error = CLIError.from(failure)
        }
        refreshState()
    }

    private func setSSH(_ on: Bool) {
        sshOn = on
        working = true
        Task {
            do {
                let result = try await app.store.cli.sshConfig(install: on)
                sshOn = result.included ?? on
                error = nil
            } catch let failure {
                error = CLIError.from(failure)
                sshOn = !on
            }
            await app.store.loadCatalog(force: true)
            working = false
        }
    }

    private func setSkill(_ on: Bool) {
        skillOn = on
        working = true
        Task {
            do {
                let result = try await app.store.cli.skill(remove: !on)
                skillOn = result.installed ?? on
                skillAgents = result.agents ?? []
                error = nil
                if on, result.installed == false {
                    error = CLIError(message: "Salvo found no coding agent on this Mac.", hint: "Install Claude Code or Codex, then turn this on again.")
                }
            } catch let failure {
                error = CLIError.from(failure)
                skillOn = !on
            }
            await app.store.loadCatalog(force: true)
            working = false
        }
    }
}

// MARK: - About

private struct AboutSection: View {
    @Environment(AppModel.self) private var app

    var body: some View {
        let catalog = app.store.catalog
        PageSection("About") {
            CardList {
                HStack(spacing: 12) {
                    Image(nsImage: SmallIcon.salvo(points: 34))
                        .accessibilityHidden(true)
                    VStack(alignment: .leading, spacing: 2) {
                        HStack(spacing: 6) {
                            Text("Salvo").font(.strong)
                            if app.isDemo { Tag(text: "demo cloud", color: .salvoAccent) }
                        }
                        if let version = catalog?.version {
                            Text("Version \(version)")
                                .font(.small)
                                .monospacedDigit()
                                .foregroundStyle(Color.inkSecondary)
                                .textSelection(.enabled)
                        } else {
                            Placeholder(width: 72)
                        }
                    }
                    Spacer(minLength: 0)
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 11)
                Row("Settings file", detail: catalog?.configPath.map { "`\(tildePath($0))`" } ?? "…", selectable: true) {
                    if let path = catalog?.configPath {
                        Button {
                            NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: path)])
                        } label: {
                            Image(systemName: "folder")
                        }
                        .buttonStyle(IconButtonStyle())
                        .help("Show in Finder")
                        .accessibilityLabel("Show your machines in Finder")
                    }
                }
                Row("Credentials", detail: catalog?.secretsWhere.map { capitalized(tildePath($0)) } ?? "…", selectable: true)
            }
        }
        .task { await app.store.loadCatalog() }
    }
}
