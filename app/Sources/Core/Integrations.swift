import AppKit
import CoreServices
import ServiceManagement
import UserNotifications


// MARK: - Apps that open a machine

/// What a click on a running machine opens.
enum OpenTarget: String, CaseIterable, Identifiable, Sendable {
    case terminal, editor

    var id: String { rawValue }
    var title: String { self == .terminal ? "Terminal" : "Editor" }
    var symbol: String { self == .terminal ? "terminal" : "chevron.left.forwardslash.chevron.right" }
}

/// How much the user uses an app, from what macOS counts for Spotlight. Reading
/// it needs no permission.
enum AppUsage {
    struct Record: Equatable, Sendable {
        /// How often the app was opened.
        var useCount: Int
        var lastUsed: Date?
        var running: Bool
    }

    /// The use count, halved for each month that the app was not used, and
    /// doubled while it runs. An app used much long ago loses to one in daily use.
    static func score(_ record: Record, now: Date = Date()) -> Double {
        let days = record.lastUsed.map { max(0, now.timeIntervalSince($0) / 86_400) } ?? 365
        return Double(record.useCount + 1) * pow(0.5, days / 30) * (record.running ? 2 : 1)
    }

    /// The index of the record with the highest score; the first wins a tie.
    static func best(_ records: [Record], now: Date = Date()) -> Int? {
        guard !records.isEmpty else { return nil }
        var best = 0
        for index in records.indices.dropFirst() where score(records[index], now: now) > score(records[best], now: now) {
            best = index
        }
        return best
    }

    static func record(bundleIdentifier: String, at url: URL) -> Record {
        var record = Record(useCount: 0, lastUsed: nil, running: false)
        if let item = MDItemCreateWithURL(nil, url as CFURL) {
            // The SDK names no constant for the use count, but Spotlight has it.
            record.useCount = (MDItemCopyAttribute(item, "kMDItemUseCount" as CFString) as? NSNumber)?.intValue ?? 0
            record.lastUsed = MDItemCopyAttribute(item, kMDItemLastUsedDate) as? Date
        }
        record.running = !NSRunningApplication.runningApplications(withBundleIdentifier: bundleIdentifier).isEmpty
        return record
    }

    /// The installed app that the user uses most, or nil when none is installed.
    /// Spotlight answers fast, but menus ask often; the answer stays for a minute.
    @MainActor static func mostUsed<App: OpenableApp>(_ apps: [App]) -> App? {
        let key = apps.map(\.bundleIdentifier).joined(separator: ",")
        if let cached = cache[key], Date().timeIntervalSince(cached.time) < 60 {
            return apps.first { $0.bundleIdentifier == cached.bundleIdentifier }
        }
        let installed = apps.compactMap { app in app.url.map { (app, $0) } }
        let index = best(installed.map { record(bundleIdentifier: $0.0.bundleIdentifier, at: $0.1) })
        let chosen = index.map { installed[$0].0 }
        cache[key] = (Date(), chosen?.bundleIdentifier)
        return chosen
    }

    @MainActor private static var cache: [String: (time: Date, bundleIdentifier: String?)] = [:]

    /// Where an app is. Launch Services answers from another process, and the
    /// menus of every machine ask, so the answer stays for a minute too.
    @MainActor static func url(of bundleIdentifier: String) -> URL? {
        if let cached = urls[bundleIdentifier], Date().timeIntervalSince(cached.time) < 60 { return cached.url }
        let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: bundleIdentifier)
        urls[bundleIdentifier] = (Date(), url)
        return url
    }

    @MainActor private static var urls: [String: (time: Date, url: URL?)] = [:]

    /// Asks for the terminals and the editors off the main thread after
    /// launch, so that the first opening of the panel does not wait for it.
    @MainActor static func warmUp() {
        let lists = [TerminalApp.allCases.map(\.bundleIdentifier), EditorApp.allCases.map(\.bundleIdentifier)]
        Task.detached(priority: .utility) {
            for list in lists {
                let found = list.map { ($0, NSWorkspace.shared.urlForApplication(withBundleIdentifier: $0)) }
                let installed = found.compactMap { id, url in url.map { (id, $0) } }
                let index = best(installed.map { record(bundleIdentifier: $0.0, at: $0.1) })
                let chosen = index.map { installed[$0].0 }
                await MainActor.run {
                    let now = Date()
                    for (id, url) in found { urls[id] = (now, url) }
                    cache[list.joined(separator: ",")] = (now, chosen)
                }
            }
        }
    }
}

/// A Mac app that can open a machine.
protocol OpenableApp: CaseIterable, Identifiable, Hashable {
    var title: String { get }
    var bundleIdentifier: String { get }
}

extension OpenableApp {
    @MainActor var url: URL? { AppUsage.url(of: bundleIdentifier) }
    @MainActor var isInstalled: Bool { url != nil }
    @MainActor static var installed: [Self] { allCases.filter(\.isInstalled) }
    @MainActor static var mostUsed: Self? { AppUsage.mostUsed(Array(allCases)) }
}

// MARK: - Terminal

enum TerminalApp: String, OpenableApp, Sendable {
    case terminal, iterm, ghostty, rex, wezterm, kitty, alacritty

    var id: String { rawValue }

    var title: String {
        switch self {
        case .terminal: return "Terminal"
        case .iterm: return "iTerm"
        case .ghostty: return "Ghostty"
        case .rex: return "Rex"
        case .wezterm: return "WezTerm"
        case .kitty: return "kitty"
        case .alacritty: return "Alacritty"
        }
    }

    var bundleIdentifier: String {
        switch self {
        case .terminal: return "com.apple.Terminal"
        case .iterm: return "com.googlecode.iterm2"
        case .ghostty: return "com.mitchellh.ghostty"
        case .rex: return "com.superlogical.rex"
        case .wezterm: return "com.github.wez.wezterm"
        case .kitty: return "net.kovidgoyal.kitty"
        case .alacritty: return "org.alacritty"
        }
    }

    /// The arguments that make a new window run `script`. Nil for the apps
    /// that open a `.command` file, and for Rex, which takes an Apple event.
    func arguments(running script: String) -> [String]? {
        switch self {
        case .terminal, .iterm, .rex: return nil
        case .ghostty, .alacritty: return ["-e", "/bin/zsh", script]
        case .wezterm: return ["start", "--always-new-process", "--", "/bin/zsh", script]
        case .kitty: return ["/bin/zsh", script]
        }
    }
}

// MARK: - Editor

/// An editor with SSH support. The raw value is the command that `salvo code --editor` takes.
enum EditorApp: String, OpenableApp, Sendable {
    case cursor, code, windsurf, zed

    var id: String { rawValue }

    var title: String {
        switch self {
        case .code: return "VS Code"
        case .cursor: return "Cursor"
        case .windsurf: return "Windsurf"
        case .zed: return "Zed"
        }
    }

    var bundleIdentifier: String {
        switch self {
        case .code: return "com.microsoft.VSCode"
        case .cursor: return "com.todesktop.230313mzl4w4u92"
        case .windsurf: return "com.exafunction.windsurf"
        case .zed: return "dev.zed.Zed"
        }
    }
}

/// Opens a terminal window that runs `salvo ssh <machine>`.
///
/// Terminal and iTerm open a small `.command` file; most other terminals get
/// the file as an argument. These need no permission from the user. Rex gets
/// an Apple event, which macOS lets the user allow once.
@MainActor
enum TerminalLauncher {
    static func shellQuote(_ text: String) -> String {
        "'" + text.replacingOccurrences(of: "'", with: "'\\''") + "'"
    }

    /// The command line that the terminal runs: `salvo ssh <machine>`.
    static func command(machine: String, cli: URL?, demo: Bool) -> String {
        command(["ssh", machine], cli: cli, demo: demo)
    }

    /// The command line for any `salvo` command.
    static func command(_ arguments: [String], cli: URL?, demo: Bool) -> String {
        let program = cli.map { shellQuote($0.path) } ?? "salvo"
        let words = [arguments[0]] + arguments.dropFirst().map { $0.wholeMatch(of: /--[a-z-]+/) != nil ? $0 : shellQuote($0) }
        return "\(program)\(demo ? " --demo" : "") \(words.joined(separator: " "))"
    }

    static func script(machine: String, cli: URL?, demo: Bool) -> String {
        """
        #!/bin/zsh
        # Made by Salvo. It opens a shell on the machine "\(machine)".
        clear
        exec \(command(machine: machine, cli: cli, demo: demo))

        """
    }

    /// A script that runs a sign-in and keeps the window until the user has read the end.
    static func loginScript(machine: String, tool: String, cli: URL?, demo: Bool) -> String {
        """
        #!/bin/zsh
        # Made by Salvo. It runs a sign-in on the machine "\(machine)".
        clear
        \(command(["login", machine, "--tool", tool], cli: cli, demo: demo))
        echo
        read -k 1 "?Press a key to close this window. "

        """
    }

    /// `failed` hears of an error that comes after the window was asked for (Rex only).
    static func open(machine: String, in app: TerminalApp, cli: URL?, demo: Bool, failed: @escaping @MainActor @Sendable (CLIError) -> Void = { _ in }) throws {
        try open(
            name: "salvo ssh \(machine)",
            machine: machine,
            script: script(machine: machine, cli: cli, demo: demo),
            in: app,
            failed: failed
        )
    }

    /// Opens a terminal window that runs `salvo login <machine> --tool <tool>`.
    static func openLogin(machine: String, tool: String, in app: TerminalApp, cli: URL?, demo: Bool, failed: @escaping @MainActor @Sendable (CLIError) -> Void = { _ in }) throws {
        try open(
            name: "salvo login \(machine) \(tool)",
            machine: machine,
            script: loginScript(machine: machine, tool: tool, cli: cli, demo: demo),
            in: app,
            failed: failed
        )
    }

    private static func open(name: String, machine: String, script: String, in app: TerminalApp, failed: @escaping @MainActor @Sendable (CLIError) -> Void) throws {
        let chosen = app.isInstalled ? app : .terminal
        guard let appURL = chosen.url else {
            throw CLIError(message: "Salvo did not find a terminal app.", hint: "Choose one in Settings.")
        }
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("salvo-terminal", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let file = folder.appendingPathComponent("\(name).command")
        try script.write(to: file, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: file.path)
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.activates = true
        if chosen == .rex {
            RexLauncher.run("/bin/zsh " + shellQuote(file.path), inSession: "salvo \(machine)", failed: failed)
        } else if let arguments = chosen.arguments(running: file.path) {
            configuration.createsNewApplicationInstance = true
            configuration.arguments = arguments
            NSWorkspace.shared.openApplication(at: appURL, configuration: configuration)
        } else {
            NSWorkspace.shared.open([file], withApplicationAt: appURL, configuration: configuration)
        }
    }
}

/// Rex keeps one session per machine, named "salvo <machine>". Each open adds
/// a tab to it, and Rex comes to the front showing it.
///
/// Rex's own command line can make a session, but it can show one only when
/// the user turned on Remote Control in Rex. Its Apple event `new session` does
/// both; macOS asks the user once to let Salvo control Rex.
@MainActor
enum RexLauncher {
    static let script = """
    on run argv
        set sessionName to item 1 of argv
        set commandLine to item 2 of argv
        tell application id "com.superlogical.rex"
            set found to (every session whose name is sessionName)
            if (count of found) is 0 then
                new session named sessionName running commandLine
            else
                set s to item 1 of found
                run command commandLine in s
                show s
            end if
            activate
        end tell
    end run
    """

    /// The `osascript` arguments. The script reads the name and the command as
    /// arguments, so neither needs quoting for AppleScript.
    static func arguments(command: String, session: String) -> [String] {
        ["-e", script, session, command]
    }

    /// Runs `osascript` and does not wait for it: the first time, macOS asks
    /// the user, and the app must not hang meanwhile.
    static func run(_ command: String, inSession session: String, failed: @escaping @MainActor @Sendable (CLIError) -> Void) {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        process.arguments = arguments(command: command, session: session)
        let errors = Pipe()
        process.standardError = errors
        process.standardOutput = FileHandle.nullDevice
        process.terminationHandler = { process in
            guard process.terminationStatus != 0 else { return }
            let text = String(decoding: errors.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
            Task { @MainActor in failed(error(from: text)) }
        }
        do {
            try process.run()
        } catch {
            failed(CLIError(message: "Salvo could not open Rex.", hint: error.localizedDescription))
        }
    }

    /// -1743: the user did not allow Salvo to control Rex.
    nonisolated static func error(from text: String) -> CLIError {
        if text.contains("-1743") {
            return CLIError(
                message: "Salvo may not control Rex.",
                hint: "Allow it in System Settings > Privacy & Security > Automation, or choose another terminal in Salvo's Settings."
            )
        }
        let detail = text.trimmingCharacters(in: .whitespacesAndNewlines)
        return CLIError(message: "Rex did not open the machine.", hint: detail.isEmpty ? "Is Rex up to date?" : detail)
    }
}

// MARK: - Where the app is

enum AppLocation {
    /// Why no other program may point into this app, or nil. Opened from the
    /// disk image or from Downloads, the app runs at a path that goes away.
    static func problem(_ url: URL) -> CLIError? {
        let path = url.standardizedFileURL.path
        let onImage = path.hasPrefix("/Volumes/")
            && (try? url.resourceValues(forKeys: [.volumeIsReadOnlyKey]))?.volumeIsReadOnly == true
        guard onImage || path.contains("/AppTranslocation/") else { return nil }
        return CLIError(
            message: "Salvo is not in your Applications folder yet.",
            hint: "Quit Salvo, drag it to Applications, open it there and do this again."
        )
    }
}

// MARK: - The command line tool

/// Puts `salvo` on the user's PATH: a link to the program inside the app.
enum CLIInstaller {
    enum State: Equatable {
        /// The link is in place and points into this app.
        case installed(at: String)
        /// Nothing named `salvo` is in the folders.
        case missing(target: String)
        /// A different `salvo` is there. Salvo does not replace it unasked.
        case other(at: String)
        /// No folder that the user can write to.
        case noFolder
    }

    /// Folders that are on a usual PATH, in order of preference.
    static func defaultFolders(home: String = NSHomeDirectory()) -> [String] {
        ["/opt/homebrew/bin", "/usr/local/bin", "\(home)/.local/bin"]
    }

    static func state(cli: URL, folders: [String] = defaultFolders(), fileManager: FileManager = .default) -> State {
        for folder in folders {
            let path = folder + "/salvo"
            if let destination = try? fileManager.destinationOfSymbolicLink(atPath: path) {
                let resolved = URL(fileURLWithPath: destination, relativeTo: URL(fileURLWithPath: folder)).standardizedFileURL.path
                return resolved == cli.standardizedFileURL.path ? .installed(at: path) : .other(at: path)
            }
            if fileManager.fileExists(atPath: path) { return .other(at: path) }
        }
        guard let folder = writableFolder(folders: folders, fileManager: fileManager) else { return .noFolder }
        return .missing(target: folder + "/salvo")
    }

    static func writableFolder(folders: [String], fileManager: FileManager = .default) -> String? {
        if let existing = folders.first(where: { fileManager.isWritableFile(atPath: $0) }) { return existing }
        // The last folder is in the user's home. Salvo can make it.
        if let last = folders.last, fileManager.isWritableFile(atPath: (last as NSString).deletingLastPathComponent) || !fileManager.fileExists(atPath: (last as NSString).deletingLastPathComponent) {
            return last
        }
        return nil
    }

    /// Makes the link. With `replace`, a `salvo` that is there already goes away first.
    @discardableResult
    static func install(cli: URL, folders: [String] = defaultFolders(), replace: Bool = false, fileManager: FileManager = .default) throws -> String {
        if let problem = AppLocation.problem(cli) { throw problem }
        let path: String
        switch state(cli: cli, folders: folders, fileManager: fileManager) {
        case .installed(let at):
            return at
        case .other(let at):
            guard replace else {
                throw CLIError(message: "Another salvo is at \(at).", hint: "Replace it, or remove it yourself.")
            }
            try fileManager.removeItem(atPath: at)
            path = at
        case .missing(let target):
            path = target
        case .noFolder:
            throw CLIError(
                message: "Salvo found no folder on your PATH that it can write to.",
                hint: "Run in a terminal: sudo ln -s \"\(cli.path)\" /usr/local/bin/salvo"
            )
        }
        try fileManager.createDirectory(atPath: (path as NSString).deletingLastPathComponent, withIntermediateDirectories: true)
        try fileManager.createSymbolicLink(atPath: path, withDestinationPath: cli.path)
        return path
    }

    static func uninstall(cli: URL, folders: [String] = defaultFolders(), fileManager: FileManager = .default) throws {
        if case .installed(let at) = state(cli: cli, folders: folders, fileManager: fileManager) {
            try fileManager.removeItem(atPath: at)
        }
    }
}

// MARK: - Launch at login

@MainActor
enum LaunchAtLogin {
    nonisolated static var isOn: Bool { SMAppService.mainApp.status == .enabled }

    /// The same, off the main thread: the answer comes from another process.
    static func current() async -> Bool {
        await Task.detached { isOn }.value
    }

    static func set(_ on: Bool) throws {
        if on {
            if SMAppService.mainApp.status != .enabled { try SMAppService.mainApp.register() }
        } else if SMAppService.mainApp.status == .enabled {
            try SMAppService.mainApp.unregister()
        }
    }
}

// MARK: - Notifications

/// The words of a notification. Each one is useful on its own.
struct NotificationText: Equatable, Sendable {
    var title: String
    var body: String
    var machine: String
    /// A click opens the sign-in of the machine, not only its page.
    var opensLogin = false

    /// `inBackground`: nobody looks at a Salvo window or the panel. A start
    /// that the user watches needs no notification.
    static func make(for event: StoreEvent, toolTitle: (String) -> String, inBackground: Bool) -> [NotificationText] {
        switch event {
        case .stoppedItself(let machine, let idleMinutes, let cost, let currency):
            var body = idleMinutes.map { "\(machine) stopped itself after \($0) idle minutes." } ?? "\(machine) stopped itself."
            if let cost { body += " The session cost \(Format.money(cost, currency))." }
            return [NotificationText(title: "\(machine) is off", body: body, machine: machine)]
        case .startFinished(let machine, let seconds, let openLogins):
            guard inBackground else { return [] }
            var texts = [NotificationText(
                title: "\(machine) is ready",
                body: "It started in \(Format.duration(seconds)). You can work on it now.",
                machine: machine
            )]
            if !openLogins.isEmpty {
                let names = ListFormatter.localizedString(byJoining: openLogins.map(toolTitle))
                texts.append(NotificationText(
                    title: "\(machine) needs a sign-in",
                    body: "\(names) \(openLogins.count == 1 ? "is" : "are") not signed in on \(machine) yet. Open Salvo to finish.",
                    machine: machine,
                    opensLogin: true
                ))
            }
            return texts
        case .startFailed(let machine, let error):
            guard inBackground else { return [] }
            let body = [error.message, error.hint].filter { !$0.isEmpty }.joined(separator: " ")
            return [NotificationText(title: "\(machine) did not start", body: body, machine: machine)]
        case .connected(let machine, let openLogins), .loginsOpen(let machine, let openLogins):
            // Only an open login is news.
            guard inBackground, !openLogins.isEmpty else { return [] }
            let names = ListFormatter.localizedString(byJoining: openLogins.map(toolTitle))
            return [NotificationText(
                title: "\(machine) needs a sign-in",
                body: "\(names) \(openLogins.count == 1 ? "is" : "are") not signed in on \(machine) yet. Open Salvo to finish.",
                machine: machine,
                opensLogin: true
            )]
        case .connectFailed(let machine, let error):
            guard inBackground else { return [] }
            let body = [error.message, error.hint].filter { !$0.isEmpty }.joined(separator: " ")
            return [NotificationText(title: "Salvo cannot reach \(machine)", body: body, machine: machine)]
        case .alert(let alert):
            // Also while a window is open: this is what the user asked to hear.
            return [NotificationText(title: alert.title, body: alert.text ?? "", machine: alert.machine ?? "")]
        }
    }
}

@MainActor
final class Notifier: NSObject, UNUserNotificationCenterDelegate {
    /// Called with the machine and whether to open its sign-in.
    var onOpenMachine: ((String, Bool) -> Void)?
    private var asked = false

    func activate() {
        UNUserNotificationCenter.current().delegate = self
    }

    /// Asks the user once whether Salvo may notify.
    func requestPermission() {
        guard !asked else { return }
        asked = true
        UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound]) { _, _ in }
    }

    func post(_ text: NotificationText) {
        requestPermission()
        let content = UNMutableNotificationContent()
        content.title = text.title
        content.body = text.body
        content.sound = .default
        content.userInfo = ["machine": text.machine, "login": text.opensLogin]
        content.threadIdentifier = text.machine
        let request = UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil)
        UNUserNotificationCenter.current().add(request)
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse) async {
        let info = response.notification.request.content.userInfo
        let machine = info["machine"] as? String
        let login = info["login"] as? Bool ?? false
        await MainActor.run {
            if let machine { self.onOpenMachine?(machine, login) }
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        [.banner, .sound]
    }
}
