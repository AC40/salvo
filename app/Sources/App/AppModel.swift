import AppKit
import Observation
import SwiftUI

/// What the main window shows.
enum SidebarItem: Hashable {
    case machine(String)
    case costs
    case clouds
    case health
}

/// A sheet over the main window.
enum WindowSheet: Identifiable, Equatable {
    case newMachine
    /// `salvo add`: a server that the user has already.
    case addServer
    /// The open sign-ins one after the other, or only the one of `tool`.
    case login(machine: String, tool: String? = nil)
    case connectCloud

    var id: String {
        switch self {
        case .newMachine: return "new"
        case .addServer: return "add"
        case .login(let machine, let tool): return "login-\(machine)-\(tool ?? "")"
        case .connectCloud: return "cloud"
        }
    }
}

/// The app's choices that are not about a cloud: which terminal, which editor.
@MainActor
@Observable
final class Preferences {
    @ObservationIgnored private let defaults: UserDefaults

    /// What a click on a running machine opens.
    var openWith: OpenTarget { didSet { defaults.set(openWith.rawValue, forKey: "openWith") } }
    /// The chosen terminal. Nil is automatic: the terminal that the user uses most.
    var terminalChoice: TerminalApp? { didSet { defaults.set(terminalChoice?.rawValue ?? "", forKey: "terminal") } }
    /// The chosen editor. Nil is automatic: the editor that the user uses most.
    var editorChoice: EditorApp? { didSet { defaults.set(editorChoice?.rawValue ?? "", forKey: "editor") } }
    var notifications: Bool { didSet { defaults.set(notifications, forKey: "notifications") } }
    /// The icon that the user gave a machine, by the machine's name: the name
    /// of a system symbol. A machine without an entry has Salvo's own mark.
    var machineIcons: [String: String] { didSet { defaults.set(machineIcons, forKey: "machineIcons") } }
    var onboardingDone: Bool { didSet { defaults.set(onboardingDone, forKey: "onboardingDone") } }
    /// The note about a full menu bar was shown. It shows once, ever.
    var menuBarNoticeShown: Bool { didSet { defaults.set(menuBarNoticeShown, forKey: "menuBarNoticeShown") } }

    init(defaults: UserDefaults) {
        self.defaults = defaults
        openWith = OpenTarget(rawValue: defaults.string(forKey: "openWith") ?? "") ?? .terminal
        terminalChoice = TerminalApp(rawValue: defaults.string(forKey: "terminal") ?? "")
        editorChoice = EditorApp(rawValue: defaults.string(forKey: "editor") ?? "")
        notifications = defaults.object(forKey: "notifications") as? Bool ?? true
        machineIcons = defaults.dictionary(forKey: "machineIcons") as? [String: String] ?? [:]
        onboardingDone = defaults.bool(forKey: "onboardingDone")
        menuBarNoticeShown = defaults.bool(forKey: "menuBarNoticeShown")
    }

    /// The terminal that opens: the chosen one while it is installed, else the most used.
    var terminal: TerminalApp {
        if let terminalChoice, terminalChoice.isInstalled { return terminalChoice }
        return TerminalApp.mostUsed ?? .terminal
    }

    /// The editor that opens. Nil when none is installed; the CLI then looks on the PATH.
    var editor: EditorApp? {
        if let editorChoice, editorChoice.isInstalled { return editorChoice }
        return EditorApp.mostUsed
    }

    /// The other target comes second in menus.
    var otherTarget: OpenTarget { openWith == .terminal ? .editor : .terminal }
}

/// The state that the panel and the windows share, and the way from a view to
/// the things only AppKit can do.
@MainActor
@Observable
final class AppModel {
    let store: Store
    let preferences: Preferences
    let isDemo: Bool
    /// Where the CLI is, for the terminal command and the command line tool.
    let cliURL: URL?

    var selection: SidebarItem?
    var sheet: WindowSheet?

    /// The machine that the arrow keys chose in the panel.
    var panelSelection: String?
    /// The machine whose icons are open to choose from, in the window.
    var iconPicker: String?
    /// The menu bar has no room for Salvo's item. The panel says so once.
    var showsMenuBarNotice = false

    @ObservationIgnored var showWindow: () -> Void = {}
    @ObservationIgnored var showSettings: () -> Void = {}
    @ObservationIgnored var showOnboarding: () -> Void = {}
    @ObservationIgnored var closePanel: () -> Void = {}
    @ObservationIgnored var quit: () -> Void = {}

    init(store: Store, preferences: Preferences, isDemo: Bool, cliURL: URL?) {
        self.store = store
        self.preferences = preferences
        self.isDemo = isDemo
        self.cliURL = cliURL
    }

    // MARK: Navigation

    func open(_ item: SidebarItem? = nil) {
        if let item { selection = item }
        if selection == nil {
            selection = store.machines.first.map { .machine($0.name) } ?? .costs
        }
        closePanel()
        showWindow()
    }

    /// Shows the machine in the window, with its icons open to choose from.
    func chooseIcon(_ machine: String) {
        open(.machine(machine))
        // The page of the machine must be there before its popover opens.
        Task { @MainActor in
            try? await Task.sleep(for: .milliseconds(250))
            iconPicker = machine
        }
    }

    func newMachine() {
        if store.accounts?.isEmpty == true {
            closePanel()
            showOnboarding()
            return
        }
        open()
        sheet = .newMachine
    }

    /// Adds a server that the user has already. It needs no cloud account,
    /// so it does not lead into the setup.
    func addServer() {
        open()
        sheet = .addServer
    }

    func signIn(_ machine: String) {
        open(.machine(machine))
        sheet = .login(machine: machine)
    }

    // MARK: Keys in the panel

    func movePanelSelection(by step: Int) {
        let names = store.machines.map(\.name)
        guard !names.isEmpty else { return }
        guard let current = panelSelection, let index = names.firstIndex(of: current) else {
            panelSelection = step > 0 ? names.first : names.last
            return
        }
        panelSelection = names[min(max(index + step, 0), names.count - 1)]
    }

    /// Presses the primary button of the chosen machine: Start, or for a
    /// running machine, shows it in the window.
    /// Returns false when no machine is chosen, so that Return keeps its
    /// usual meaning for a focused control.
    func activatePanelSelection() -> Bool {
        guard let name = panelSelection, let machine = store.machine(name) else { return false }
        switch store.primaryAction(for: machine) {
        case .start, .connect: store.start(name)
        // Stop is in the row's menu, not on the row, so Return does not stop.
        case .stop, nil: open(.machine(name))
        }
        return true
    }

    // MARK: Actions on a machine

    func openTerminal(_ machine: String) {
        closePanel()
        do {
            try TerminalLauncher.open(machine: machine, in: preferences.terminal, cli: cliURL, demo: isDemo) { [weak self] error in
                self?.store.actionErrors[machine] = error
            }
        } catch {
            store.actionErrors[machine] = CLIError.from(error)
        }
    }

    /// Runs a sign-in that needs a real terminal: `salvo login <machine> --tool <tool>`.
    func openLoginInTerminal(_ machine: String, tool: String) {
        do {
            try TerminalLauncher.openLogin(machine: machine, tool: tool, in: preferences.terminal, cli: cliURL, demo: isDemo) { [weak self] error in
                self?.store.actionErrors[machine] = error
            }
        } catch {
            store.actionErrors[machine] = CLIError.from(error)
        }
    }

    func openEditor(_ machine: String) {
        closePanel()
        Task { await store.openInEditor(machine, editor: preferences.editor?.rawValue) }
    }

    /// What a click on a running machine does: Settings say terminal or editor.
    func open(_ machine: String, with target: OpenTarget) {
        switch target {
        case .terminal: openTerminal(machine)
        case .editor: openEditor(machine)
        }
    }

    func openMachine(_ machine: String) { open(machine, with: preferences.openWith) }

    /// "Open Terminal" or "Open in Zed".
    func openTitle(_ target: OpenTarget) -> String {
        switch target {
        case .terminal: return "Open in \(preferences.terminal.title)"
        case .editor: return "Open in \(preferences.editor?.title ?? "Editor")"
        }
    }

    /// The answer to `ssh_not_included`: make `ssh <machine>` work, then open the editor.
    func setUpSSHAndOpenEditor(_ machine: String) {
        Task {
            do {
                _ = try await store.cli.sshConfig(install: true)
                await store.loadCatalog(force: true)
                await store.openInEditor(machine, editor: preferences.editor?.rawValue)
            } catch {
                store.actionErrors[machine] = CLIError.from(error)
            }
        }
    }

    /// "salvo ssh dev", or "ssh dev" once `ssh <machine>` works.
    func sshCommand(_ machine: MachineView) -> String {
        store.catalog?.sshIncluded == true ? "ssh \(machine.name)" : (machine.ssh ?? "salvo ssh \(machine.name)")
    }

    func toolTitle(_ id: String?) -> String {
        store.catalog?.toolTitle(id) ?? fallbackToolTitles[id ?? ""] ?? id ?? "A tool"
    }

    private var fallbackToolTitles: [String: String] {
        ["claude": "Claude Code", "codex": "Codex", "opencode": "opencode", "github": "GitHub", "tailscale": "Tailscale", "t3": "T3 Code"]
    }
}
