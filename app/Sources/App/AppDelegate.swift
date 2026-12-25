import AppKit
import SwiftUI

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    private(set) var app: AppModel?
    private var statusItem: StatusItemController?
    private var windows: WindowManager?
    private let notifier = Notifier()
    private var pendingURLs: [URL] = []
    private var backdropWindow: NSWindow?
    private var terminationSource: DispatchSourceSignal?
    private var selfCheck: SelfCheck?
    private var cliURL: URL?
    private var store: Store?
    private var earlyEvents: [StoreEvent] = []

    /// Runs before AppKit starts. The first look at the machines takes about
    /// as long as AppKit does, so it begins here.
    override init() {
        super.init()
        guard !AppEnvironment.isTesting else { return }
        Trace.mark("main")
        let cliURL = ProcessTransport.findExecutable()
        let transport = ProcessTransport(executable: cliURL, demo: AppEnvironment.isDemo)
        let store = Store(
            cli: SalvoCLI(transport: transport),
            cacheURL: AppEnvironment.supportFolder.appendingPathComponent("machines.json")
        )
        store.seenAlert = (AppEnvironment.defaults.object(forKey: "seenAlert") as? NSNumber)?.int64Value
        store.onSeenAlert = { AppEnvironment.defaults.set(NSNumber(value: $0), forKey: "seenAlert") }
        // Notifications need the rest of the app. What happens before that waits.
        store.onEvent = { [weak self] event in self?.earlyEvents.append(event) }
        store.startWatching()
        self.cliURL = cliURL
        self.store = store
    }

    /// The running app, for App Intents.
    static var shared: AppDelegate? { NSApp.delegate as? AppDelegate }

    func applicationDidFinishLaunching(_ notification: Notification) {
        // The unit tests load into the app. It then starts nothing by itself.
        guard !AppEnvironment.isTesting else { return }

        guard let store else { return }
        let preferences = Preferences(defaults: AppEnvironment.defaults)
        let app = AppModel(store: store, preferences: preferences, isDemo: AppEnvironment.isDemo, cliURL: cliURL)
        let windows = WindowManager(app: app)
        let statusItem = StatusItemController(app: app)
        self.app = app
        self.windows = windows
        self.statusItem = statusItem

        app.showWindow = { [weak windows] in windows?.showMain() }
        app.showSettings = { [weak windows] in windows?.showSettings() }
        app.showOnboarding = { [weak windows] in windows?.showOnboarding() }
        app.closePanel = { [weak statusItem] in statusItem?.closePanel() }
        app.quit = { NSApp.terminate(nil) }

        NSApp.mainMenu = MainMenu.make(target: self)

        notifier.activate()
        notifier.onOpenMachine = { [weak app] machine, login in
            if login { app?.signIn(machine) } else { app?.open(machine.isEmpty ? nil : .machine(machine)) }
        }
        store.onEvent = { [weak self] event in self?.notify(event) }
        for event in earlyEvents { notify(event) }
        earlyEvents = []

        Trace.mark("launched")
        AppUsage.warmUp()
        stopCleanlyOnTerminationSignal()
        Task {
            await store.loadEverything()
            Trace.mark("loaded")
            // First launch without a cloud: lead into the setup.
            if store.accounts?.isEmpty == true, !preferences.onboardingDone {
                windows.showOnboarding()
            }
        }

        for url in pendingURLs { handle(url) }
        pendingURLs = []

        let selfCheck = CommandLine.arguments.contains("--self-check")
        checkMenuBarItem(statusItem, app: app, quiet: selfCheck || CommandLine.arguments.contains("--show"))

        // `--self-check` tries the menu bar item and the panel without a
        // person and ends the app. `--press-item` does what a click on the
        // item does, once.
        if selfCheck {
            let check = SelfCheck(app: app, statusItem: statusItem)
            self.selfCheck = check
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.2) {
                Task { await check.run() }
            }
        } else if CommandLine.arguments.contains("--press-item") {
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.8) { statusItem.pressItem() }
        }

        // For development and for pictures: `--appearance light` or `dark`.
        if let index = CommandLine.arguments.firstIndex(of: "--appearance"), CommandLine.arguments.count > index + 1 {
            NSApp.appearance = NSAppearance(named: CommandLine.arguments[index + 1] == "light" ? .aqua : .darkAqua)
        }

        // For development: `--show panel`, `--show window`, `--show costs`,
        // `--show settings` or `--show setup` opens that part at launch.
        // `--show agents` opens the panel with the card of all agents, and
        // `--show icons` the icons of the first machine.
        if let index = CommandLine.arguments.firstIndex(of: "--show"), CommandLine.arguments.count > index + 1 {
            let what = CommandLine.arguments[index + 1]
            let backdrop = CommandLine.arguments.contains("--backdrop")
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.6) {
                switch what {
                case "panel":
                    statusItem.openPanel()
                    if backdrop { self.showBackdrop(behind: statusItem) }
                case "settings": windows.showSettings()
                case "setup": windows.showOnboarding()
                case "agents":
                    statusItem.openPanel()
                    // The machines come with the first answer of the watch.
                    DispatchQueue.main.asyncAfter(deadline: .now() + 3) {
                        if let machine = app.store.machines.first(where: { $0.activeAgents.count > 1 }) {
                            NotificationCenter.default.post(name: .showAgentsCard, object: machine.name)
                        }
                    }
                case "icons":
                    DispatchQueue.main.asyncAfter(deadline: .now() + 2) {
                        if let machine = app.store.machines.first { app.chooseIcon(machine.name) }
                    }
                case "costs": app.open(.costs)
                case "clouds": app.open(.clouds)
                case "health": app.open(.health)
                default: app.open()
                }
            }
        }
    }

    /// Looks at the item in the menu bar a moment after launch, when macOS
    /// has placed it. On a display with a notch a full menu bar has no room
    /// for a new item, and macOS then keeps it off screen without a word.
    /// The app cannot change that, but it can say so: once, in the panel at
    /// the top right, with the ways to reach Salvo meanwhile.
    private func checkMenuBarItem(_ statusItem: StatusItemController, app: AppModel, quiet: Bool) {
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) {
            let health = statusItem.health()
            if AppEnvironment.isDemo || !health.isWellFormed || !health.isOnScreen {
                NSLog("Salvo menu bar item: %@", health.description)
            }
            // Only the place counts. An item that is covered for a moment (a
            // menu bar that hides itself, an app in full screen) is not hidden.
            guard !health.isOnScreen, !quiet, !app.preferences.menuBarNoticeShown else { return }
            app.preferences.menuBarNoticeShown = true
            app.showsMenuBarNotice = true
            statusItem.openPanel()
        }
    }

    /// For pictures of the panel: a window with a calm picture behind it, so
    /// that a capture shows the glass and nothing of the user's screen.
    private func showBackdrop(behind statusItem: StatusItemController) {
        guard let frame = statusItem.panelFrame else { return }
        let window = NSWindow(contentRect: frame.insetBy(dx: -40, dy: -160), styleMask: [.borderless], backing: .buffered, defer: false)
        window.level = NSWindow.Level(rawValue: NSWindow.Level.popUpMenu.rawValue - 1)
        window.isReleasedWhenClosed = false
        window.ignoresMouseEvents = true
        window.contentView = NSHostingView(rootView: BackdropView())
        window.orderFront(nil)
        backdropWindow = window
    }

    private func notify(_ event: StoreEvent) {
        guard let app, app.preferences.notifications else { return }
        let inBackground = !(windows?.hasVisibleWindow ?? false) && !(statusItem?.isPanelOpen ?? false)
        let texts = NotificationText.make(for: event, toolTitle: { app.toolTitle($0) }, inBackground: inBackground)
        for text in texts { notifier.post(text) }
    }

    // MARK: Life cycle

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if !flag { app?.open() }
        return true
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        guard let app else { return .terminateNow }
        // Also a server that is being added, which is not in the list yet.
        let busy = app.store.operations.values.filter(\.isRunning).min { $0.machine < $1.machine }
        guard let operation = busy else { return .terminateNow }
        // The command goes on without the app, but nobody sees how it ends.
        let alert = NSAlert()
        let verb: String
        switch operation.kind {
        case .up where operation.isFinishing: verb = "finishing its start"
        case .up: verb = operation.existing ? "connecting" : "starting"
        case .down: verb = "stopping"
        case .add: verb = "being added"
        case .remove: verb = operation.existing ? "being removed" : "being deleted"
        }
        alert.messageText = "\(operation.machine) is still \(verb)."
        alert.informativeText = operation.kind == .up && !operation.existing
            ? "If you quit now, it goes on, but you do not see whether it worked. A server whose start fails can keep costing money until you open Salvo again."
            : "If you quit now, it goes on, but you do not see whether it worked."
        alert.addButton(withTitle: "Wait")
        alert.addButton(withTitle: "Quit Anyway")
        NSApp.activate()
        return alert.runModal() == .alertFirstButtonReturn ? .terminateCancel : .terminateNow
    }

    func applicationWillTerminate(_ notification: Notification) {
        app?.store.stopWatching()
    }

    /// `kill` ends the app without `applicationWillTerminate`. Stop the
    /// `salvo watch` process first, so that it does not outlive the app.
    private func stopCleanlyOnTerminationSignal() {
        signal(SIGTERM, SIG_IGN)
        let source = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
        source.setEventHandler { [weak self] in
            MainActor.assumeIsolated {
                self?.app?.store.stopWatching()
            }
            exit(0)
        }
        source.resume()
        terminationSource = source
    }

    // MARK: salvo:// links

    func application(_ application: NSApplication, open urls: [URL]) {
        guard app != nil else {
            pendingURLs += urls
            return
        }
        for url in urls { handle(url) }
    }

    private func handle(_ url: URL) {
        guard let app, let link = SalvoLink(url) else { return }
        // Any web page can hold such a link. It works for a machine that is
        // here, and what costs money or stops work needs a yes.
        if let name = link.machine {
            guard let machine = app.store.machine(name) else {
                app.open()
                return
            }
            if !(link.isStop && machine.existing == true), let question = link.question, !confirm(question) { return }
        }
        switch link {
        case .open(let machine):
            app.open(machine.map { .machine($0) })
        case .start(let machine):
            app.store.start(machine)
            statusItem?.openPanel()
        case .stop(let machine):
            // Salvo never stops a server of the user's own. Show it instead.
            if app.store.machine(machine)?.existing == true {
                app.open(.machine(machine))
                return
            }
            app.store.stop(machine)
            statusItem?.openPanel()
        case .costs:
            app.open(.costs)
        case .new:
            app.newMachine()
        case .login(let machine):
            app.signIn(machine)
        }
    }

    private func confirm(_ question: SalvoLink.Question) -> Bool {
        let alert = NSAlert()
        alert.messageText = question.title
        alert.informativeText = question.text
        alert.addButton(withTitle: question.yes)
        alert.addButton(withTitle: "Cancel")
        NSApp.activate()
        return alert.runModal() == .alertFirstButtonReturn
    }

    // MARK: Menu actions

    @objc func showAbout() {
        windows?.showSettings()
        NotificationCenter.default.post(name: .showAboutPane, object: nil)
    }

    @objc func showSettings() { windows?.showSettings() }
    @objc func showOnboarding() { windows?.showOnboarding() }
    @objc func showMainWindow() { app?.open() }
    @objc func newMachine() { app?.newMachine() }
    @objc func addServer() { app?.addServer() }
    @objc func showMachines() { app?.open(app?.store.machines.first.map { .machine($0.name) }) }
    @objc func showCosts() { app?.open(.costs) }
    @objc func showClouds() { app?.open(.clouds) }
    @objc func showHealth() { app?.open(.health) }
}

private struct BackdropView: View {
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        ZStack {
            LinearGradient(
                colors: scheme == .dark
                    ? [Color(red: 0.16, green: 0.13, blue: 0.42), Color(red: 0.05, green: 0.06, blue: 0.14)]
                    : [Color(red: 0.72, green: 0.76, blue: 0.99), Color(red: 0.96, green: 0.90, blue: 0.95)],
                startPoint: .topLeading,
                endPoint: .bottomTrailing
            )
            Circle()
                .fill(Color(red: 0.98, green: 0.62, blue: 0.42).opacity(scheme == .dark ? 0.55 : 0.75))
                .frame(width: 260, height: 260)
                .blur(radius: 50)
                .offset(x: 110, y: -120)
            Circle()
                .fill(Color(red: 0.36, green: 0.82, blue: 0.76).opacity(scheme == .dark ? 0.45 : 0.6))
                .frame(width: 240, height: 240)
                .blur(radius: 55)
                .offset(x: -120, y: 190)
        }
    }
}

extension Notification.Name {
    static let showAboutPane = Notification.Name("app.salvo.showAboutPane")
}

/// A `salvo://` link: `salvo://open`, `salvo://open/dev`, `salvo://start/dev`,
/// `salvo://stop/dev`, `salvo://costs`, `salvo://new`, `salvo://login/dev`.
enum SalvoLink: Equatable {
    case open(machine: String?)
    case start(machine: String)
    case stop(machine: String)
    case costs
    case new
    case login(machine: String)

    /// The machine that the link names.
    var machine: String? {
        switch self {
        case .open(let machine): return machine
        case .start(let machine), .stop(let machine), .login(let machine): return machine
        case .costs, .new: return nil
        }
    }

    var isStop: Bool {
        if case .stop = self { return true }
        return false
    }

    struct Question: Equatable {
        var title: String
        var text: String
        var yes: String
    }

    /// What the app asks before it follows the link, or nil for a link that
    /// only shows something.
    var question: Question? {
        switch self {
        case .start(let machine):
            return Question(title: "Start \(machine)?", text: "A link asks Salvo to start this machine. A cloud machine costs money while it runs.", yes: "Start")
        case .stop(let machine):
            return Question(title: "Stop \(machine)?", text: "A link asks Salvo to stop this machine.", yes: "Stop")
        case .login(let machine):
            return Question(title: "Sign in on \(machine)?", text: "A link asks Salvo to begin the open sign-ins of this machine. Salvo starts it when it is off.", yes: "Sign In")
        case .open, .costs, .new:
            return nil
        }
    }

    init?(_ url: URL) {
        guard url.scheme?.lowercased() == "salvo" else { return nil }
        let action = url.host()?.lowercased() ?? ""
        let machine = url.pathComponents.dropFirst().first?.nonEmpty
        // The name becomes an argument of the command line program, where a
        // text such as "--all" would be an option.
        if let machine, machine.wholeMatch(of: /[a-z][a-z0-9-]{0,23}/) == nil { return nil }
        switch (action, machine) {
        case ("open", let machine): self = .open(machine: machine)
        case ("start", let machine?): self = .start(machine: machine)
        case ("stop", let machine?): self = .stop(machine: machine)
        case ("costs", _): self = .costs
        case ("new", _): self = .new
        case ("login", let machine?): self = .login(machine: machine)
        default: return nil
        }
    }
}
