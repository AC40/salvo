import Foundation
import Testing
@testable import Salvo

@Suite("Logins")
@MainActor
struct LoginTests {
    /// A small fake of `salvo login --json`: the documented lines, with a
    /// pause where the real one waits for the user.
    static func script(_ body: String) throws -> URL {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("salvo-login-\(UUID().uuidString).sh")
        try ("#!/bin/sh\n" + body + "\n").write(to: url, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: url.path)
        return url
    }

    @Test("Two logins, one after the other, with a code to type back")
    func flow() async throws {
        let url = try Self.script(#"""
        printf '{"login":{"tool":"github","kind":"start","title":"Sign in to GitHub","help":"A browser tab opens. Enter the code that the terminal shows."}}\n'
        printf '{"login":{"tool":"github","kind":"output","text":"! First copy your one-time code: \\u001b[1mWDJB-MJHT\\u001b[0m\\r\\n"}}\n'
        printf '{"login":{"tool":"github","kind":"link","url":"https://github.com/login/device"}}\n'
        printf '{"login":{"tool":"github","kind":"output","text":"Press Enter to continue > "}}\n'
        read answer
        printf '{"login":{"tool":"github","kind":"done","detail":""}}\n'
        printf '{"login":{"tool":"claude","kind":"start","title":"Sign in to Claude","help":"Approve, then paste the code back."}}\n'
        printf '{"login":{"tool":"claude","kind":"output","text":"Paste code here if prompted > "}}\n'
        read code
        printf '{"login":{"tool":"claude","kind":"output","text":"wrong code: %s\\r\\n"}}\n' "$code"
        printf '{"login":{"tool":"claude","kind":"failed"}}\n'
        printf '{"login":{"tool":"t3","kind":"skipped","detail":"It needs the Tailscale login first."}}\n'
        printf '{"result":{"machine":"dev","tools":[{"id":"github","installed":true,"logged_in":true},{"id":"claude","installed":true,"logged_in":false}]}}\n'
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let cli = SalvoCLI(transport: ProcessTransport(executable: url, demo: true))
        let session = LoginSession(machine: "dev")
        let finished = Counter()
        session.start(cli: cli) { finished.increment() }

        try await StoreTests.wait("the prompt") { session.current?.output.contains("Press Enter") == true }
        let github = try #require(session.current)
        #expect(github.title == "Sign in to GitHub")
        #expect(github.help.hasPrefix("A browser tab opens."))
        #expect(github.link?.absoluteString == "https://github.com/login/device")
        #expect(github.code == "WDJB-MJHT")
        #expect(!github.output.contains("\u{1B}"), "The color codes of the terminal are gone.")
        #expect(!github.output.contains("\r"))
        #expect(session.isRunning)

        session.send("")
        try await StoreTests.wait("the second login") { session.steps.count == 2 && session.current?.output.contains("Paste code") == true }
        #expect(session.steps[0].state == .done)
        session.send("abc")

        try await StoreTests.wait("the end") { session.finished }
        #expect(session.steps.map(\.state) == [.done, .failed, .skipped])
        #expect(session.steps[1].output.contains("wrong code: abc"))
        #expect(session.steps[2].detail == "It needs the Tailscale login first.")
        #expect(session.stillOpen.map(\.id) == ["claude"])
        #expect(!session.isRunning)
        #expect(finished.value == 1)
        #expect(session.error == nil)
    }

    @Test("A skipped login stays open, and the next one starts")
    func skip() async throws {
        let url = try Self.script(#"""
        printf '{"login":{"tool":"codex","kind":"start","title":"Sign in to Codex"}}\n'
        read line
        [ "$line" = "salvo:skip codex" ] || exit 1
        printf '{"login":{"tool":"codex","kind":"skipped","detail":"Do it later."}}\n'
        printf '{"login":{"tool":"t3","kind":"start","title":"Pair the T3 Code app"}}\n'
        printf '{"login":{"tool":"t3","kind":"done"}}\n'
        printf '{"result":{"machine":"dev","tools":[{"id":"codex","installed":true,"logged_in":false},{"id":"t3","installed":true,"logged_in":true}]}}\n'
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let session = LoginSession(machine: "dev")
        session.start(cli: SalvoCLI(transport: ProcessTransport(executable: url, demo: true)))
        try await StoreTests.wait("the first login") { session.current?.tool == "codex" }
        #expect(session.canSkip)
        session.skip()
        try await StoreTests.wait("the end") { session.finished }
        #expect(session.error == nil)
        #expect(session.steps.map(\.state) == [.skipped, .done])
        #expect(session.stillOpen.map(\.id) == ["codex"])
    }

    @Test("Sign In next to one tool asks for that tool only")
    func oneTool() async throws {
        let transport = ScriptedTransport()
        transport.on(["login"], .failure("dev is off.", hint: ""))
        let session = LoginSession(machine: "dev")
        session.start(cli: SalvoCLI(transport: transport), tool: "t3")
        try await StoreTests.wait { session.finished }
        #expect(transport.commands.first?.arguments == ["login", "dev", "--tool", "t3", "--json"])
        #expect(!session.canSkip)
    }

    @Test("A question of the login gets its answer as a line")
    func question() async throws {
        let url = try Self.script(#"""
        printf '{"login":{"tool":"github","kind":"start","title":"Sign in to GitHub","help":"A browser tab opens. Enter the code that Salvo shows."}}\n'
        printf '{"login":{"tool":"github","kind":"ask","id":"github-copy","title":"Use the GitHub login of this Mac?","help":"Salvo sends it over SSH to dev.","detail":"octocat"}}\n'
        read answer
        printf '{"login":{"tool":"github","kind":"output","text":"answer: %s\\n"}}\n' "$answer"
        printf '{"login":{"tool":"github","kind":"done","detail":"octocat"}}\n'
        printf '{"result":{"machine":"dev","tools":[{"id":"github","installed":true,"logged_in":true}]}}\n'
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let session = LoginSession(machine: "dev")
        session.start(cli: SalvoCLI(transport: ProcessTransport(executable: url, demo: true)))

        try await StoreTests.wait("the question") { session.current?.question != nil }
        let question = try #require(session.current?.question)
        #expect(question.id == "github-copy")
        #expect(question.title == "Use the GitHub login of this Mac?")
        #expect(question.detail == "octocat")
        #expect(session.current?.waitsForText == false, "A question needs a button, not typed text.")

        session.answer(true)
        #expect(session.current?.question == nil)
        try await StoreTests.wait("the end") { session.finished }
        #expect(session.steps.map(\.state) == [.done])
        #expect(session.steps[0].output.contains("answer: yes"))
        #expect(session.stillOpen.isEmpty)
    }

    @Test("A question with several logins sends the chosen ones")
    func severalLogins() async throws {
        let url = try Self.script(#"""
        printf '{"login":{"tool":"github","kind":"start","title":"Sign in to GitHub"}}\n'
        printf '{"login":{"tool":"github","kind":"ask","id":"github-copy","title":"Use the GitHub logins of this Mac?","multiple":true,"options":[{"id":"octocat","label":"octocat","detail":"active on this Mac","selected":true},{"id":"octocat-work","label":"octocat-work","selected":true},{"id":"old","label":"old","detail":"GitHub does not take this login any more.","disabled":true}]}}\n'
        read answer
        printf '{"login":{"tool":"github","kind":"output","text":"answer: %s\\n"}}\n' "$answer"
        printf '{"login":{"tool":"github","kind":"done","detail":"octocat, octocat-work"}}\n'
        printf '{"result":{"machine":"dev","tools":[{"id":"github","installed":true,"logged_in":true}]}}\n'
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let session = LoginSession(machine: "dev")
        session.start(cli: SalvoCLI(transport: ProcessTransport(executable: url, demo: true)))

        try await StoreTests.wait("the question") { session.current?.question != nil }
        let question = try #require(session.current?.question)
        #expect(question.multiple)
        #expect(question.options.map(\.id) == ["octocat", "octocat-work", "old"])
        #expect(question.options[2].disabled == true)

        session.answer(true, chosen: ["octocat", "octocat-work"])
        try await StoreTests.wait("the end") { session.finished }
        #expect(session.steps[0].output.contains("answer: octocat,octocat-work"))
        #expect(session.steps[0].detail == "octocat, octocat-work")
    }

    @Test("A sign-in that needs a terminal moves there")
    func terminal() {
        let session = LoginSession(machine: "dev")
        session.preview([
            LoginEvent(tool: "opencode", kind: .start, title: "Connect a model provider to opencode"),
            LoginEvent(tool: "opencode", kind: .ask, title: "opencode signs in inside a terminal", detail: "salvo login dev --tool opencode", id: "terminal"),
        ])
        #expect(session.current?.question?.id == "terminal")
        session.apply(LoginEvent(tool: "opencode", kind: .moved, detail: "Finish it in the terminal window."))
        #expect(session.steps.map(\.state) == [.moved])
        #expect(session.steps[0].detail == "Finish it in the terminal window.")
    }

    @Test("The answer field shows only when the sign-in waits at a prompt")
    func prompt() {
        var step = LoginSession.Step(id: 0, tool: "github", title: "Sign in to GitHub", help: "")
        #expect(!step.waitsForText)
        step.output = "! First copy your one-time code: WDJB-MJHT\nOpen this URL to continue in your web browser: https://github.com/login/device\n"
        #expect(!step.waitsForText)
        step.output += "Paste code here if prompted > "
        #expect(step.waitsForText)
    }

    @Test("A login command that fails shows the CLI's error")
    func failure() async throws {
        let transport = ScriptedTransport()
        transport.on(["login"], .failure("dev is off.", hint: "Start it first: salvo up dev"))
        let session = LoginSession(machine: "dev")
        session.start(cli: SalvoCLI(transport: transport))
        try await StoreTests.wait { session.finished }
        #expect(session.error?.message == "dev is off.")
        #expect(session.steps.isEmpty)
        #expect(transport.commands.first?.arguments == ["login", "dev", "--json"])
        #expect(transport.commands.first?.keepsInputOpen == true)
    }

    @Test("Codes and escape sequences")
    func cleaning() {
        #expect(LoginSession.clean("\u{1B}[1;32mok\u{1B}[0m\r\n") == "ok\n")
        #expect(LoginSession.clean("\u{1B}]0;title\u{07}text") == "text")
        #expect(LoginSession.findCode(in: "code: ABCD-1234 then") == "ABCD-1234")
        #expect(LoginSession.findCode(in: "no code here, only https://example.com/a-b") == nil)
    }
}

@Suite("System integration")
struct IntegrationTests {
    @Test("Notifications say something useful on their own")
    func notifications() {
        let title: (String) -> String = { ["claude": "Claude Code", "codex": "Codex"][$0] ?? $0 }
        let stopped = NotificationText.make(
            for: .stoppedItself(machine: "dev", idleMinutes: 30, cost: 0.21, currency: "EUR"),
            toolTitle: title,
            inBackground: false
        )
        #expect(stopped == [NotificationText(title: "dev is off", body: "dev stopped itself after 30 idle minutes. The session cost € 0.21.", machine: "dev")])

        let ready = NotificationText.make(for: .startFinished(machine: "dev", seconds: 62, openLogins: ["claude", "codex"]), toolTitle: title, inBackground: true)
        #expect(ready.count == 2)
        #expect(ready[0].title == "dev is ready")
        #expect(ready[0].body.hasPrefix("It started in 1 min."))
        #expect(ready[1].title == "dev needs a sign-in")
        #expect(ready[1].body == "Claude Code and Codex are not signed in on dev yet. Open Salvo to finish.")

        // The user watches the start: no notification.
        #expect(NotificationText.make(for: .startFinished(machine: "dev", seconds: 62, openLogins: []), toolTitle: title, inBackground: false).isEmpty)

        let failed = NotificationText.make(
            for: .startFailed(machine: "render", error: CLIError(message: "No server of this size is free.", hint: "Try another size.")),
            toolTitle: title,
            inBackground: true
        )
        #expect(Format.uptime(47 * 3600) == "47 h")
        #expect(Format.uptime(12 * 86400 + 3600) == "12 days")

        let alert = AlertInfo(id: 1, machine: "studio", title: "Tailscale on studio is down", text: "Stopped, since 14:02.")
        #expect(NotificationText.make(for: .alert(alert), toolTitle: title, inBackground: false)
            == [NotificationText(title: "Tailscale on studio is down", body: "Stopped, since 14:02.", machine: "studio")])

        #expect(failed == [NotificationText(title: "render did not start", body: "No server of this size is free. Try another size.", machine: "render")])
    }

    @Test("salvo:// links")
    func links() throws {
        #expect(SalvoLink(try #require(URL(string: "salvo://open"))) == .open(machine: nil))
        #expect(SalvoLink(try #require(URL(string: "salvo://open/dev"))) == .open(machine: "dev"))
        #expect(SalvoLink(try #require(URL(string: "salvo://start/render"))) == .start(machine: "render"))
        #expect(SalvoLink(try #require(URL(string: "SALVO://stop/dev"))) == .stop(machine: "dev"))
        #expect(SalvoLink(try #require(URL(string: "salvo://costs"))) == .costs)
        #expect(SalvoLink(try #require(URL(string: "salvo://new"))) == .new)
        #expect(SalvoLink(try #require(URL(string: "salvo://start"))) == nil, "A start needs a machine.")
        #expect(SalvoLink(try #require(URL(string: "salvo://delete/dev"))) == nil, "A link never deletes.")
        #expect(SalvoLink(try #require(URL(string: "https://example.com/start/dev"))) == nil)
        for name in ["--all", "--force", "--size=xl", "-f", "dev;x", "Dev", "--tool=opencode,x%3Bcurl"] {
            #expect(SalvoLink(try #require(URL(string: "salvo://stop/\(name)"))) == nil, "\(name) must not reach the command line.")
        }
        #expect(SalvoLink.start(machine: "dev").question?.yes == "Start", "A web page must not start a machine without a yes.")
        #expect(SalvoLink.stop(machine: "dev").question != nil)
        #expect(SalvoLink.login(machine: "dev").question != nil)
        #expect(SalvoLink.open(machine: "dev").question == nil)
    }

    @Test("Only web pages and T3 Code open from a sign-in")
    func signInLinks() {
        #expect(LoginSession.safeLink("https://github.com/login/device") != nil)
        #expect(LoginSession.safeLink("t3code://pair?t=1") != nil)
        for text in ["file:///Volumes/x/run.command", "smb://203.0.113.9/share", "/Applications/Utilities/Terminal.app", "salvo://stop/dev", "http://example.com", "ssh://example.com", "-a", "https://"] {
            #expect(LoginSession.safeLink(text) == nil, "\(text) must not open.")
        }
    }

    @Test("The terminal command quotes what it must")
    @MainActor
    func terminal() {
        let cli = URL(fileURLWithPath: "/Applications/Salvo's App.app/Contents/Helpers/salvo")
        #expect(TerminalLauncher.command(machine: "dev", cli: cli, demo: false) == #"'/Applications/Salvo'\''s App.app/Contents/Helpers/salvo' ssh 'dev'"#)
        #expect(TerminalLauncher.command(machine: "dev", cli: nil, demo: true) == "salvo --demo ssh 'dev'")
        #expect(TerminalLauncher.script(machine: "dev", cli: nil, demo: false).hasPrefix("#!/bin/zsh\n"))
        #expect(TerminalLauncher.command(["login", "--tool=x;touch y", "--x$(id)"], cli: nil, demo: false) == "salvo login '--tool=x;touch y' '--x$(id)'")
        #expect(TerminalLauncher.command(["login", "dev", "--tool", "opencode"], cli: nil, demo: true) == "salvo --demo login 'dev' --tool 'opencode'")
        #expect(TerminalLauncher.loginScript(machine: "dev", tool: "opencode", cli: nil, demo: false).contains("\nsalvo login 'dev' --tool 'opencode'\n"))
    }

    @Test("The command line tool: install, find, refuse to replace, remove")
    func installer() throws {
        let fileManager = FileManager.default
        let root = fileManager.temporaryDirectory.appendingPathComponent("salvo-install-\(UUID().uuidString)")
        defer { try? fileManager.removeItem(at: root) }
        let bin = root.appendingPathComponent("bin").path
        let other = root.appendingPathComponent("home/.local/bin").path
        try fileManager.createDirectory(atPath: bin, withIntermediateDirectories: true)
        let cli = root.appendingPathComponent("Salvo.app/Contents/Helpers/salvo")
        try fileManager.createDirectory(at: cli.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data("#!/bin/sh\n".utf8).write(to: cli)
        let folders = [bin, other]

        #expect(CLIInstaller.state(cli: cli, folders: folders) == .missing(target: bin + "/salvo"))
        let path = try CLIInstaller.install(cli: cli, folders: folders)
        #expect(path == bin + "/salvo")
        #expect(try fileManager.destinationOfSymbolicLink(atPath: path) == cli.path)
        #expect(CLIInstaller.state(cli: cli, folders: folders) == .installed(at: path))
        // Installing again changes nothing.
        #expect(try CLIInstaller.install(cli: cli, folders: folders) == path)

        try CLIInstaller.uninstall(cli: cli, folders: folders)
        #expect(!fileManager.fileExists(atPath: path))

        // Somebody else's salvo: found, and not replaced unasked.
        try Data("other".utf8).write(to: URL(fileURLWithPath: path))
        #expect(CLIInstaller.state(cli: cli, folders: folders) == .other(at: path))
        #expect(throws: CLIError.self) { try CLIInstaller.install(cli: cli, folders: folders) }
        #expect(try String(contentsOfFile: path, encoding: .utf8) == "other")
        try CLIInstaller.install(cli: cli, folders: folders, replace: true)
        #expect(CLIInstaller.state(cli: cli, folders: folders) == .installed(at: path))

        // No folder on the PATH yet: the one in the home folder is made.
        let fresh = [root.appendingPathComponent("missing/bin").path]
        #expect(CLIInstaller.state(cli: cli, folders: fresh) == .missing(target: fresh[0] + "/salvo"))
        try CLIInstaller.install(cli: cli, folders: fresh)
        #expect(CLIInstaller.state(cli: cli, folders: fresh) == .installed(at: fresh[0] + "/salvo"))
    }

    @Test("The idle outlook of a running machine")
    func outlook() throws {
        let now = Date(timeIntervalSince1970: 1_797_384_000)
        var machine = MachineView(name: "dev", state: .running)
        machine.config = MachineConfig(idleMinutes: 45)
        var outlook = IdleOutlook(machine, now: now)
        #expect(outlook.figure == "When idle")
        #expect(outlook.caption == "after 45 quiet minutes")
        #expect(outlook.line == nil, "The summary of the CLI says more.")

        machine.status = AgentStatus(idle: IdleInfo(stopAt: now.addingTimeInterval(12 * 60 + 5), policy: IdlePolicy(minutes: 45)))
        outlook = IdleOutlook(machine, now: now)
        #expect(outlook.figure == "in 12 min")
        #expect(outlook.line == "Idle · stops in 12 min")

        machine.status?.idle?.keepUntil = now.addingTimeInterval(2 * 3600)
        outlook = IdleOutlook(machine, now: now)
        #expect(outlook.figure == "for 2 h")
        #expect(outlook.line?.hasPrefix("Kept up until ") == true)
        // A keep that is over does not count.
        machine.status?.idle?.keepUntil = now.addingTimeInterval(-60)
        #expect(IdleOutlook(machine, now: now).figure == "in 12 min")

        machine.config?.alwaysOn = true
        #expect(IdleOutlook(machine, now: now).figure == "Never")
    }

    @Test("The headline of a machine is the first sentence of its summary, but keeps the news of one that is off")
    func headline() {
        var machine = MachineView(name: "dev", state: .running)
        machine.summary = "Idle for 4 min. Deletes itself at 04:25, if it stays idle."
        #expect(machine.headline(state: .running) == "Idle for 4 min")
        machine.summary = "Off. Last ran on 5 Dec, for 2 h."
        #expect(machine.headline(state: .off) == "Off. Last ran on 5 Dec, for 2 h")
        machine.summary = ""
        #expect(machine.headline(state: .off) == "Off")
    }

    @Test("The setup takes a location near the user, and a free name")
    func setupDefaults() {
        let locations = [("nbg1", "eu"), ("hel1", "eu"), ("ash", "us"), ("sin", "asia")].map { CloudLocation(id: $0.0, city: nil, country: nil, group: $0.1) }
        func nearest(_ zone: String) -> String { CloudConnect.nearest(in: locations, preferred: "hel1", timeZone: zone) }
        #expect(nearest("Europe/Berlin") == "hel1", "The cloud's default stays when it is near.")
        #expect(nearest("America/New_York") == "ash")
        #expect(nearest("Australia/Sydney") == "sin")
        #expect(nearest("Africa/Cairo") == "hel1")
        #expect(nearest("UTC") == "hel1")
        #expect(CloudConnect.nearest(in: [], preferred: "hel1", timeZone: "Asia/Tokyo") == "hel1")
        #expect(Onboarding.freeName(among: []) == "dev")
        #expect(Onboarding.freeName(among: ["dev", "dev2"]) == "dev3")
    }
}

@Suite("Which app opens a machine")
struct AppUsageTests {
    let now = Date(timeIntervalSince1970: 1_800_000_000)

    func days(_ n: Double) -> Date { now.addingTimeInterval(-n * 86_400) }

    @Test("The app in daily use wins over one used much more, long ago")
    func recentWins() {
        let old = AppUsage.Record(useCount: 800, lastUsed: days(200), running: false)
        let daily = AppUsage.Record(useCount: 10, lastUsed: days(0.2), running: false)
        #expect(AppUsage.best([old, daily], now: now) == 1)
    }

    @Test("Of two apps in use today, the one used more wins")
    func countWins() {
        let terminal = AppUsage.Record(useCount: 10, lastUsed: days(0.1), running: true)
        let zed = AppUsage.Record(useCount: 1294, lastUsed: days(0.2), running: true)
        #expect(AppUsage.best([terminal, zed], now: now) == 1)
    }

    @Test("A running app counts double; a tie keeps the first")
    func runningAndTies() {
        let a = AppUsage.Record(useCount: 50, lastUsed: days(1), running: false)
        let b = AppUsage.Record(useCount: 50, lastUsed: days(1), running: true)
        #expect(AppUsage.best([a, b], now: now) == 1)
        #expect(AppUsage.best([a, a], now: now) == 0)
        #expect(AppUsage.best([], now: now) == nil)
    }

    @Test("Each terminal gets a way to run the script")
    func terminalArguments() {
        #expect(TerminalApp.terminal.arguments(running: "/s") == nil)
        #expect(TerminalApp.iterm.arguments(running: "/s") == nil)
        #expect(TerminalApp.ghostty.arguments(running: "/s") == ["-e", "/bin/zsh", "/s"])
        #expect(TerminalApp.wezterm.arguments(running: "/s")?.last == "/s")
    }

    @Test("Rex gets the session name and the command as arguments, not inside the script")
    @MainActor
    func rex() {
        #expect(TerminalApp.rex.arguments(running: "/s") == nil)
        let arguments = RexLauncher.arguments(command: "/bin/zsh '/tmp/a b.command'", session: "salvo dev")
        #expect(arguments.count == 4)
        #expect(arguments[0] == "-e")
        #expect(arguments[2] == "salvo dev")
        #expect(arguments[3] == "/bin/zsh '/tmp/a b.command'")
        #expect(!arguments[1].contains("salvo dev"))
        #expect(RexLauncher.error(from: "execution error: Not authorized to send Apple events to Rex. (-1743)").message == "Salvo may not control Rex.")
        #expect(RexLauncher.error(from: "").hint == "Is Rex up to date?")
    }
}

@Suite("Open with")
@MainActor
struct OpenWithTests {
    @Test("A terminal opens by default; the choices are kept")
    func preferences() throws {
        let name = "app.salvo.Salvo.tests.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let first = Preferences(defaults: defaults)
        #expect(first.openWith == .terminal)
        #expect(first.terminalChoice == nil && first.editorChoice == nil)
        #expect(first.otherTarget == .editor)
        first.openWith = .editor
        first.editorChoice = .zed
        let second = Preferences(defaults: defaults)
        #expect(second.openWith == .editor && second.editorChoice == .zed && second.otherTarget == .terminal)
        second.editorChoice = nil
        #expect(Preferences(defaults: defaults).editorChoice == nil)
    }
}
