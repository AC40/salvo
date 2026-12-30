import SwiftUI
import Testing
@testable import Salvo

/// Writes the pictures in app/Snapshots. Run the tests, then look at them.
@Suite("Snapshots of the main states")
@MainActor
struct SnapshotTests {
    /// A start of `machine`, played from the recorded events up to `count`.
    static func progress(machine: String, fixture: String = "up.ndjson", events count: Int, startedSecondsAgo: TimeInterval = 42) throws -> OperationProgress {
        var progress = OperationProgress(machine: machine, kind: .up, started: Snapshot.now.addingTimeInterval(-startedSecondsAgo))
        let events = try Fixture.lines(fixture).compactMap { line -> StepEvent? in
            if case .event(let event) = try CLILineDecoder.decode(line, as: UpResult.self) { return event }
            return nil
        }
        for (index, var event) in events.prefix(count).enumerated() {
            // Spread the recorded steps over the time, so that the list shows durations.
            event.seconds = event.kind == .stepDone ? [0.4, 0.2, 1.1, 21, 38, 3.2, 96, 44, 6.4, 0.9, 18, 27, 1.6, 0.3, 52][index % 15] : event.seconds
            event.time = Snapshot.now.addingTimeInterval(-max(1, startedSecondsAgo * Double(count - index) / Double(count)))
            progress.apply(event, at: Snapshot.now)
        }
        return progress
    }

    // MARK: Panel

    @Test func panel() async throws {
        let app = try Snapshot.app { store in
            // dev has been idle for a while: it shows the planned stop.
            var machines = store.machines
            if let index = machines.firstIndex(where: { $0.name == "studio" }) {
                machines[index].status?.idle?.stopAt = nil
            }
            store.seed(machines: machines)
        }
        try await Snapshot.render("panel", width: Metrics.panelWidth, ground: .panel, app: app) {
            PanelView()
        }
    }

    @Test func panelWhileStarting() async throws {
        let app = try Snapshot.app { store in
            store.seed(operations: ["render": try Self.progress(machine: "render", fixture: "up-logins-open.ndjson", events: 11, startedSecondsAgo: 23)])
        }
        try await Snapshot.render("panel-starting", width: Metrics.panelWidth, ground: .panel, app: app) {
            PanelView()
        }
    }

    @Test func panelStopRefused() async throws {
        let app = try Snapshot.app { store in
            store.stopRefusals["dev"] = CLIError(
                message: "dev is working: Claude Code is working in ~/dev/storefront.",
                hint: "Wait for it to finish, or stop anyway: salvo down dev --force"
            )
        }
        try await Snapshot.render("panel-stop-refused", width: Metrics.panelWidth, ground: .panel, app: app, only: .dark) {
            PanelView()
        }
    }

    @Test func panelIdleCountdownAndLogins() async throws {
        let app = try Snapshot.app { store in
            var machines = store.machines
            if let index = machines.firstIndex(where: { $0.name == "dev" }) {
                let withLogins: MachineView = try Snapshot.result("status-dev-logins.json")
                machines[index] = withLogins
                machines[index].summary = "Idle for 18 min."
                machines[index].status?.idle?.active = false
                machines[index].status?.idle?.stopAt = Snapshot.now.addingTimeInterval(12 * 60 + 20)
                machines[index].status?.agents = []
            }
            if let index = machines.firstIndex(where: { $0.name == "studio" }) {
                machines[index].status?.idle?.keepUntil = Snapshot.now.addingTimeInterval(2 * 3600)
                machines[index].summary = "Kept up until \(Format.clock(Snapshot.now.addingTimeInterval(2 * 3600)))."
            }
            store.seed(machines: machines)
        }
        try await Snapshot.render("panel-idle-and-logins", width: Metrics.panelWidth, ground: .panel, app: app, only: .light) {
            PanelView()
        }
    }

    @Test func panelStartFailed() async throws {
        let app = try Snapshot.app { store in
            var progress = try Self.progress(machine: "render", fixture: "up-logins-open.ndjson", events: 9, startedSecondsAgo: 31)
            progress.apply(StepEvent(kind: .stepFail, step: "server", title: "Starting the server", detail: "Demo cloud has no demo-32 server in demo1 right now.", hint: "Try again in a few minutes, or start once with another size."))
            progress.finish(error: CLIError(message: "Demo cloud has no demo-32 server in demo1 right now.", hint: "Try again in a few minutes, or start once with another size."), at: Snapshot.now)
            store.seed(operations: ["render": progress])
        }
        try await Snapshot.render("panel-start-failed", width: Metrics.panelWidth, ground: .panel, app: app, only: .light) {
            PanelView()
        }
    }

    @Test func panelKeysAndFullMenuBar() async throws {
        let app = try Snapshot.app()
        // The row that the arrow keys chose, and the one-time note about a
        // menu bar without room for Salvo's item.
        app.panelSelection = "render"
        app.showsMenuBarNotice = true
        try await Snapshot.render("panel-keys-and-notice", width: Metrics.panelWidth, ground: .panel, app: app, only: .dark) {
            PanelView()
        }
    }

    @Test func panelEmpty() async throws {
        let app = try Snapshot.app { store in
            store.seed(machines: [], accounts: [])
        }
        try await Snapshot.render("panel-empty", width: Metrics.panelWidth, ground: .panel, app: app, only: .light) {
            PanelView()
        }
    }

    @Test func panelNoConnectionAndManyMachines() async throws {
        let app = try Snapshot.app { store in
            var machines = store.machines
            for (index, name) in ["a-machine-with-a-very-long-name-for-the-nightly-builds", "ci-1", "ci-2", "scratch"].enumerated() {
                var copy = machines[2]
                copy.name = name
                copy.summary = index == 0 ? "Off. Last ran on 12 Dec, for 6 h 40 min." : "Off. It never ran."
                machines.append(copy)
            }
            machines[0].state = .unreachable
            machines[0].summary = "The cloud says dev runs, but it does not answer."
            machines[0].hint = "Wait a minute. If it stays like this, stop it and start it again."
            store.seed(machines: machines, connectionError: CLIError(
                message: "Salvo cannot reach Demo cloud.",
                hint: "Check your network. This list is from the last time it worked."
            ))
        }
        try await Snapshot.render("panel-offline-many", width: Metrics.panelWidth, ground: .panel, app: app, only: .dark) {
            PanelView()
        }
    }

    // MARK: Servers of the user's own

    /// The added server of the recording, up for three hours at the time of the snapshots.
    static func existingServer(name: String = "lab") throws -> MachineView {
        let list: MachineList = try Fixture.result("ls-existing.json")
        var lab = try #require(list.machines?.first)
        lab.name = name
        lab.summary = "Claude Code is working. Salvo watches this server and never stops it."
        lab.server?.created = Snapshot.now.addingTimeInterval(-(3 * 3600 + 22 * 60))
        lab.status?.booted = lab.server?.created
        // A minute per sample, ending now, so that the charts have a shape.
        let loads: [Double] = [3, 4, 2, 6, 18, 41, 37, 22, 9, 5, 4, 12, 28, 31, 14, 6, 3, 2, 2, 4]
        lab.status?.history = loads.enumerated().map { index, cpu in
            HistorySample(t: Snapshot.now.addingTimeInterval(Double(index - loads.count + 1) * 60).timeIntervalSince1970, cpu: cpu, mem: 4 + cpu / 10, active: cpu > 20)
        }
        lab.status?.system?.cpuPercent = 4
        lab.status?.agents = [AgentSession(tool: "claude", project: "~/src/pipeline", lastActive: Snapshot.now, active: true)]
        return lab
    }

    @Test func panelWithServersOfYourOwn() async throws {
        let app = try Snapshot.app { store in
            var nas = try Self.existingServer(name: "nas")
            nas.state = .unreachable
            nas.status = nil
            nas.providerTitle = "Your server"
            nas.summary = "nas does not answer over SSH."
            nas.hint = "Check that `ssh nas` works, then connect again."
            // One paid machine runs: only it counts in the header.
            let paid = store.machines.filter { $0.name == "studio" }
            store.seed(machines: paid + [try Self.existingServer(), nas])
        }
        try await Snapshot.render("panel-your-servers", width: Metrics.panelWidth, ground: .panel, app: app) {
            PanelView()
        }
    }

    @Test func machineExisting() async throws {
        let app = try Snapshot.app { store in
            store.seed(machines: store.machines + [try Self.existingServer()])
        }
        let machine = try #require(app.store.machine("lab"))
        try await Snapshot.render("machine-your-server", width: 760, app: app) {
            MachineDetailView(machine: machine)
        }
        try await Snapshot.render("machine-your-server-settings", width: 760, app: app, only: .light) {
            MachineDetailView(machine: machine, tab: .settings)
        }
    }

    /// A small server that Salvo only watches, with one dead service.
    static func watchedServer() throws -> MachineView {
        var pi = try existingServer(name: "pi")
        pi.providerTitle = "Your server"
        pi.summary = "Up for 12 days."
        pi.server?.created = Snapshot.now.addingTimeInterval(-12 * 86400 - 3600)
        pi.status?.booted = pi.server?.created
        pi.type = nil
        pi.config?.location = nil
        pi.config?.existing = ExistingServer(sshHost: "pi", address: "100.64.0.9", watchOnly: true)
        pi.config?.services = ["tailscaled", "uptimekuma", "docker:redis"]
        pi.config?.alerts = true
        pi.status?.agents = []
        pi.status?.tools = []
        pi.services = [
            WatchedService(id: "tailscaled", title: "Tailscale", about: "Tailscale node agent", state: .up, since: Snapshot.now.addingTimeInterval(-12 * 86400)),
            WatchedService(id: "uptimekuma", about: "Uptime Kuma", state: .down, detail: "failed with the exit code 1", since: Snapshot.now.addingTimeInterval(-240)),
            WatchedService(id: "docker:redis", title: "redis", about: "redis:8", state: .up, since: Snapshot.now.addingTimeInterval(-86400)),
        ]
        return pi
    }

    @Test func machineWatched() async throws {
        let app = try Snapshot.app { store in
            store.seed(machines: store.machines + [try Self.watchedServer()])
        }
        let machine = try #require(app.store.machine("pi"))
        try await Snapshot.render("machine-watched", width: 760, app: app) {
            MachineDetailView(machine: machine)
        }
        try await Snapshot.render("service-picker", width: 360, app: app, only: .dark) {
            ServicePicker(machine: machine, preset: machine.services! + [
                WatchedService(id: "pihole-FTL", title: "Pi-hole", about: "Pi-hole FTL", state: .up),
                WatchedService(id: "ssh", title: "SSH", about: "OpenBSD Secure Shell server", state: .up),
            ])
        }
    }

    @Test func panelWithADeadService() async throws {
        let app = try Snapshot.app { store in
            var gone = try Self.watchedServer()
            gone.name = "nas"
            gone.state = .off
            gone.status = nil
            gone.services = nil
            gone.alarm = true
            gone.summary = "Off. Last seen 5 min ago."
            store.seed(machines: [try Self.watchedServer(), gone])
        }
        try await Snapshot.render("panel-service-down", width: Metrics.panelWidth, ground: .panel, app: app) {
            PanelView()
        }
    }

    @Test func addServerWatchOnly() async throws {
        let app = try Snapshot.app()
        let flow = try addFlow(app: app)
        flow.toolChoice = .none
        try await renderAdd("add-server-watch-only", flow, app: app, only: .light)
    }

    private func addFlow(app: AppModel) throws -> AddServerFlow {
        let flow = AddServerFlow(store: app.store)
        let hosts: AddHostList = try Fixture.result("add-hosts.json")
        flow.hosts = hosts.hosts
        if let nas = hosts.hosts?.first(where: { !$0.isAdded }) { flow.choose(nas) }
        return flow
    }

    private func renderAdd(_ name: String, _ flow: AddServerFlow, app: AppModel, only: Snapshot.Appearance? = nil) async throws {
        try await Snapshot.render(name, width: AddServerSheet.size.width, height: AddServerSheet.size.height, app: app, only: only) {
            AddServerContent(flow: flow, close: {})
                .frame(width: AddServerSheet.size.width, height: AddServerSheet.size.height)
        }
    }

    @Test func addServerForm() async throws {
        let app = try Snapshot.app()
        try await renderAdd("add-server", try addFlow(app: app), app: app)
    }

    @Test func addServerFailed() async throws {
        let app = try Snapshot.app()
        let flow = try addFlow(app: app)
        var progress = OperationProgress(machine: "nas", kind: .add, started: Snapshot.now.addingTimeInterval(-2))
        progress.apply(StepEvent(kind: .stepStart, step: "probe", title: "Logging in with your SSH config"), at: Snapshot.now)
        let error = CLIError(
            message: "dev may not use sudo without a password on nas.",
            hint: "Allow it on the server, then add it again:\n  echo 'dev ALL=(ALL) NOPASSWD:ALL' | sudo tee /etc/sudoers.d/90-salvo-dev"
        )
        progress.apply(StepEvent(kind: .stepFail, step: "probe", title: "Logging in with your SSH config", detail: error.message), at: Snapshot.now)
        progress.finish(error: error, at: Snapshot.now)
        flow.preview(phase: .adding, progress: progress, error: error)
        try await renderAdd("add-server-failed", flow, app: app, only: .light)
    }

    @Test func addServerAdded() async throws {
        let app = try Snapshot.app { store in
            store.seed(machines: store.machines + [try Self.existingServer()])
        }
        let flow = AddServerFlow(store: app.store)
        flow.draft = AddServerDraft(host: "lab", name: "lab")
        var progress = OperationProgress(machine: "lab", kind: .add, started: Snapshot.now.addingTimeInterval(-6))
        for line in try Fixture.lines("add.ndjson") {
            if case .event(let event) = try CLILineDecoder.decode(line, as: UpResult.self) { progress.apply(event, at: Snapshot.now) }
        }
        progress.needLogin = ["t3"]
        progress.finish(at: Snapshot.now)
        let result: UpResult = try Fixture.result("add.ndjson")
        flow.preview(phase: .added, progress: progress, result: result)
        try await renderAdd("add-server-added", flow, app: app, only: .dark)
    }

    // MARK: Window

    @Test func machineRunning() async throws {
        let app = try Snapshot.app { store in
            // `salvo status` fills the tool states. One login is open.
            var machines = store.machines
            if let index = machines.firstIndex(where: { $0.name == "dev" }) {
                var full: MachineView = try Snapshot.result("status-dev-logins.json")
                // Claude Code works, so it is signed in. Codex is not.
                if let claude = full.status?.tools?.firstIndex(where: { $0.id == "claude" }) { full.status?.tools?[claude].loggedIn = true }
                machines[index] = full
            }
            store.seed(machines: machines)
        }
        let machine = try #require(app.store.machine("dev"))
        try await Snapshot.render("machine-running", width: 760, app: app) {
            MachineDetailView(machine: machine)
        }
        for tab in [MachineTab.tools, .sessions, .settings] {
            try await Snapshot.render("machine-\(tab.rawValue)", width: 760, app: app, only: tab == .settings ? nil : .light) {
                MachineDetailView(machine: machine, tab: tab)
            }
        }
    }

    @Test func machineOff() async throws {
        let app = try Snapshot.app()
        let machine = try #require(app.store.machine("render"))
        try await Snapshot.render("machine-off", width: 760, app: app, only: .light) {
            MachineDetailView(machine: machine)
        }
    }

    @Test func machineStartingWithImageBuild() async throws {
        let app = try Snapshot.app { store in
            store.seed(operations: ["render": try Self.progress(machine: "render", events: 13, startedSecondsAgo: 221)])
        }
        let machine = try #require(app.store.machine("render"))
        try await Snapshot.render("machine-starting", width: 760, height: 760, app: app, only: .dark) {
            MachineDetailView(machine: machine)
        }
    }

    @Test func newMachine() async throws {
        let app = try Snapshot.app()
        try await Snapshot.render("new-machine", width: 540, height: 590, app: app) {
            NewMachineSheet()
        }
    }

    @Test func costs() async throws {
        let app = try Snapshot.app()
        try await Snapshot.render("costs", width: 760, app: app) {
            CostsView()
        }
    }

    @Test func clouds() async throws {
        let app = try Snapshot.app()
        try await Snapshot.render("clouds", width: 760, app: app, only: .light) {
            CloudsView()
        }
    }

    @Test func health() async throws {
        let app = try Snapshot.app()
        try await Snapshot.render("health", width: 760, app: app, only: .dark) {
            HealthView()
        }
    }

    @Test func healthAfterFix() async throws {
        let fixed: DoctorResult = try Snapshot.result("doctor-fix.json")
        let app = try Snapshot.app { store in store.seed(doctor: fixed) }
        try await Snapshot.render("health-fixed", width: 760, app: app, only: .light) {
            HealthView(checksOnAppear: false)
        }
    }

    @Test func signIn() async throws {
        let app = try Snapshot.app()
        let session = LoginSession(machine: "dev")
        session.preview(try Fixture.lines("login.ndjson").prefix(8).compactMap { line in
            if case .login(let event) = try CLILineDecoder.decode(line, as: ToolsResult.self) { return event }
            return nil
        })
        try await Snapshot.render("sign-in", width: 480, app: app, only: .dark) {
            LoginFlowView(session: session)
                .padding(24)
                .salvoGround()
        }
    }

    @Test func signInQuestion() async throws {
        let app = try Snapshot.app()
        let session = LoginSession(machine: "dev")
        session.preview([
            LoginEvent(tool: "tailscale", kind: .start, title: "Sign in to Tailscale"),
            LoginEvent(tool: "tailscale", kind: .done, title: nil, help: nil, text: nil, url: nil, detail: "dev.tail-demo.ts.net"),
            LoginEvent(tool: "github", kind: .start, title: "Sign in to GitHub", help: "A browser tab opens. Enter the code that Salvo shows."),
            LoginEvent(tool: "github", kind: .ask, title: "Use the GitHub login of this Mac?", help: "Salvo sends it over SSH to dev, and nowhere else. No browser, no code.", text: nil, url: nil, detail: "octocat", id: "github-copy"),
        ])
        try await Snapshot.render("sign-in-question", width: 480, app: app, only: .dark) {
            LoginFlowView(session: session)
                .padding(24)
                .salvoGround()
        }
    }

    @Test func signInQuestionSeveralLogins() async throws {
        let app = try Snapshot.app()
        let session = LoginSession(machine: "dev")
        session.preview([
            LoginEvent(tool: "github", kind: .start, title: "Sign in to GitHub", help: "A browser tab opens. Enter the code that Salvo shows."),
            LoginEvent(
                tool: "github", kind: .ask, title: "Use the GitHub logins of this Mac?",
                help: "Salvo sends them over SSH to dev, and nowhere else. No browser, no code. Change the active one there with: gh auth switch",
                id: "github-copy",
                options: [
                    LoginOption(id: "octocat", label: "octocat", detail: "active on this Mac", selected: true),
                    LoginOption(id: "octocat-work", label: "octocat-work", selected: true),
                    LoginOption(id: "octocat-old", label: "octocat-old", detail: "GitHub does not take this login any more. Renew it on this Mac: gh auth login", disabled: true),
                ],
                multiple: true
            ),
        ])
        try await Snapshot.render("sign-in-question-logins", width: 480, app: app) {
            LoginFlowView(session: session)
                .padding(24)
                .salvoGround()
        }
    }

    @Test func settings() async throws {
        let app = try Snapshot.app()
        try await Snapshot.render("settings", width: SettingsView.width, app: app) {
            SettingsView()
        }
    }

    // MARK: Setup

    private func onboarding(_ step: Onboarding.Step, app: AppModel, edit: (Onboarding) throws -> Void = { _ in }) throws -> Onboarding {
        let model = Onboarding(store: app.store)
        model.draft = .fresh(store: app.store, name: "dev")
        model.step = step
        let places: LocationsResult = try Snapshot.result("locations.json")
        model.locations = places.locations ?? []
        try edit(model)
        return model
    }

    private func renderOnboarding(_ name: String, _ model: Onboarding, app: AppModel, only: Snapshot.Appearance? = nil) async throws {
        let size = OnboardingView.size
        try await Snapshot.render(name, width: size.width, height: size.height, app: app, only: only) {
            OnboardingContent(model: model, close: {})
                .frame(width: size.width, height: size.height)
        }
    }

    @Test func onboardingConnect() async throws {
        // The recorded catalog of the fixtures has a login that Salvo found.
        let catalog: Catalog = try Fixture.result("catalog.json")
        let app = try Snapshot.app { store in
            store.seed(machines: [], catalog: catalog, accounts: [])
        }
        try await renderOnboarding("setup-1-connect", try onboarding(.connect, app: app), app: app)
    }

    @Test func onboardingCredentials() async throws {
        let app = try Snapshot.app { store in store.seed(machines: [], accounts: []) }
        let model = try onboarding(.credentials, app: app) { model in
            if let hetzner = app.store.catalog?.provider(kind: "hetzner") { model.connect.choose(hetzner) }
            model.connect.values["token"] = "not-a-real-token"
            model.connect.seed(account: "", title: nil, locations: [], location: "", error: CLIError(
                message: "Hetzner Cloud did not accept the token.",
                hint: "Make a new token with Read & Write permission and paste it again."
            ))
        }
        try await renderOnboarding("setup-1-key", model, app: app, only: .light)
    }

    @Test func onboardingMachine() async throws {
        let app = try Snapshot.app { store in store.seed(machines: []) }
        try await renderOnboarding("setup-2-machine", try onboarding(.machine, app: app), app: app)
        let model = try onboarding(.machine, app: app) { $0.customizing = true }
        try await renderOnboarding("setup-2-customize", model, app: app, only: .light)
    }

    @Test func onboardingStart() async throws {
        let app = try Snapshot.app { store in
            store.seed(operations: ["dev": try Self.progress(machine: "dev", fixture: "up-logins-open.ndjson", events: 9, startedSecondsAgo: 14)])
        }
        try await renderOnboarding("setup-3-start", try onboarding(.start, app: app), app: app)
    }

    @Test func onboardingReady() async throws {
        let app = try Snapshot.app { store in
            // The volume is new, so no tool is signed in on it yet.
            var machines = store.machines
            if let index = machines.firstIndex(where: { $0.name == "dev" }) {
                machines[index] = try Snapshot.result("status-dev-logins.json")
            }
            store.seed(machines: machines)
        }
        try await renderOnboarding("setup-4-ready", try onboarding(.start, app: app), app: app)
    }

    /// `dev` is ready, and its tools still install behind that.
    private func installing(_ store: Store) throws {
        var machines = store.machines
        guard let index = machines.firstIndex(where: { $0.name == "dev" }) else { return }
        machines[index].summary = "Installing your tools."
        machines[index].status?.setup = SetupInfo(phase: "running", title: "Docker")
        machines[index].status?.agents = []
        machines[index].status?.tools = []
        store.seed(machines: machines)
    }

    @Test func toolsInstallBehindTheWork() async throws {
        let app = try Snapshot.app { try installing($0) }
        try await renderOnboarding("setup-4-installing", try onboarding(.start, app: app), app: app, only: .light)
        try await Snapshot.render("panel-installing", width: Metrics.panelWidth, ground: .panel, app: app, only: .light) {
            PanelView()
        }
        let machine = try #require(app.store.machine("dev"))
        try await Snapshot.render("machine-installing", width: 760, app: app, only: .dark) {
            MachineDetailView(machine: machine)
        }
        let failed = try Snapshot.app { store in
            var machines = store.machines
            machines[0].status?.setup = SetupInfo(phase: "failed", failed: ["codex"], error: "npm error: no space left on device")
            store.seed(machines: machines)
        }
        let broken = try #require(failed.store.machine("dev"))
        try await Snapshot.render("machine-install-failed", width: 760, app: failed, only: .light) {
            MachineDetailView(machine: broken)
        }
    }

    @Test func onboardingSignIn() async throws {
        let app = try Snapshot.app()
        let model = try onboarding(.signIn, app: app) { model in
            let session = LoginSession(machine: "dev")
            session.preview([
                LoginEvent(tool: "github", kind: .start, title: "Sign in to GitHub", help: "A browser tab opens. Enter the code that Salvo shows."),
                LoginEvent(tool: "github", kind: .output, text: "! First copy your one-time code: \u{1B}[1mWDJB-MJHT\u{1B}[0m\r\nOpen this URL to continue in your web browser: https://github.com/login/device\r\n"),
                LoginEvent(tool: "github", kind: .link, url: "https://github.com/login/device"),
            ])
            model.login = session
        }
        try await renderOnboarding("setup-5-sign-in", model, app: app, only: .dark)
    }

    // MARK: Glyph

    @Test func glyphs() async throws {
        let app = try Snapshot.app()
        try await Snapshot.render("glyph-states", width: 560, app: app) {
            GlyphSheet()
        }
    }

    @Test func brandMarks() async throws {
        let app = try Snapshot.app()
        try await Snapshot.render("brand-marks", width: 560, app: app) {
            BrandSheet()
        }
    }

    // MARK: Agents and icons

    /// Six agents on one machine: the panel shows one line and a count.
    private static func manyAgents(_ store: Store) {
        var machines = store.machines
        guard let index = machines.firstIndex(where: { $0.name == "dev" }) else { return }
        machines[index].status?.agents = [
            AgentSession(tool: "claude", project: "~/.t3/worktrees/storefront/t3-c7fd6397", lastActive: Snapshot.now, active: true),
            AgentSession(tool: "claude", project: "~/.t3/worktrees/storefront/t3-55a1e535", lastActive: Snapshot.now, active: true),
            AgentSession(tool: "codex", project: "~/dev/api", lastActive: Snapshot.now, active: true),
            AgentSession(tool: "opencode", project: "~/dev/ios-app", lastActive: Snapshot.now, active: true),
            AgentSession(tool: "claude", project: "~/dev/docs", lastActive: Snapshot.now.addingTimeInterval(-22 * 60), active: false),
            AgentSession(tool: "codex", project: "~/dev/landing", lastActive: Snapshot.now.addingTimeInterval(-3 * 3600), active: false),
        ]
        store.seed(machines: machines)
    }

    @Test func panelManyAgents() async throws {
        let app = try Snapshot.app { Self.manyAgents($0) }
        try await Snapshot.render("panel-many-agents", width: Metrics.panelWidth, ground: .panel, app: app, only: .dark) {
            PanelView()
        }
        // The card that shows next to the panel while the pointer is on the line.
        let machine = try #require(app.store.machine("dev"))
        try await Snapshot.render("agents-card", width: AgentCard.width, ground: .panel, app: app) {
            AgentCard(machine: machine)
        }
    }

    @Test func machineIcons() async throws {
        let app = try Snapshot.app()
        // The snapshots share their preferences: leave them as they were.
        let before = app.preferences.machineIcons
        defer { app.preferences.machineIcons = before }
        app.preferences.machineIcons = ["studio": "hammer", "dev": "brain", "render": "film"]
        try await Snapshot.render("panel-icons", width: Metrics.panelWidth, ground: .panel, app: app, only: .dark) {
            PanelView()
        }
        try await Snapshot.render("machine-icon-picker", width: 262, app: app) {
            MachineIconPicker(machine: "dev")
        }
        try await Snapshot.render("machine-icon-states", width: 560, app: app, only: .dark) {
            IconSheet()
        }
    }
}

extension LoginEvent {
    init(tool: String, kind: LoginKind, title: String? = nil, help: String? = nil, text: String? = nil, url: String? = nil) {
        self.init(tool: tool, kind: kind, title: title, help: help, text: text, url: url, detail: nil)
    }
}

/// Every mark of another product, at the sizes of the app, at work and at rest.
private struct BrandSheet: View {
    private let ids = [
        "claude", "codex", "opencode", "tailscale", "github", "t3", "rex", "herdr", "nomac", "docker",
        "node", "python", "bun", "go", "rust", "hetzner", "azure", "gcp", "fake", "unknown",
    ]

    var body: some View {
        LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 12), count: 5), alignment: .leading, spacing: 16) {
            ForEach(ids, id: \.self) { id in
                VStack(alignment: .leading, spacing: 6) {
                    HStack(spacing: 10) {
                        BrandMark(id: id, size: 32)
                        BrandMark(id: id, size: 16)
                        BrandMark(id: id, size: 13)
                        BrandMark(id: id, size: 16, quiet: true)
                    }
                    Text(id).font(.system(size: 11)).foregroundStyle(.secondary)
                }
            }
        }
        .padding(24)
    }
}

/// A machine's mark with an icon of the user's choice, in every state.
private struct IconSheet: View {
    private let states: [MachineState] = [.off, .starting, .running, .stopping, .unreachable]
    private let icons = ["brain", "hammer", "film", "server.rack", "bolt", "chevron.left.forwardslash.chevron.right"]

    var body: some View {
        VStack(alignment: .leading, spacing: 18) {
            ForEach(icons, id: \.self) { icon in
                HStack(spacing: 12) {
                    ForEach(states, id: \.rawValue) { state in
                        HStack(alignment: .bottom, spacing: 8) {
                            MachineMark(state: state, progress: 0.45, size: 44, icon: icon)
                            MachineMark(state: state, progress: 0.45, size: 18, icon: icon)
                            MachineMark(state: state, progress: 0.45, size: 16, icon: icon)
                        }
                    }
                }
            }
        }
        .padding(20)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// The menu bar glyph and the mark of a machine in every state, large and at
/// their real size.
private struct GlyphSheet: View {
    private let fills: [(String, GlyphFill)] = [
        ("Nothing runs", .absent),
        ("Something runs", .present),
        ("Starting", .partial(0.45)),
        ("Needs attention", .alert),
    ]
    private let states: [MachineState] = [.off, .starting, .running, .stopping, .unreachable]

    var body: some View {
        VStack(alignment: .leading, spacing: 22) {
            Text("Menu bar glyph").font(.system(size: 13, weight: .semibold))
            HStack(spacing: 28) {
                ForEach(fills, id: \.0) { name, fill in
                    VStack(spacing: 8) {
                        Image(nsImage: MenuBarGlyph.image(fill)).resizable().interpolation(.high).frame(width: 72, height: 72)
                        Image(nsImage: MenuBarGlyph.image(fill))
                        Text(name).font(.system(size: 11)).foregroundStyle(.secondary)
                    }
                }
            }
            Text("Machine mark").font(.system(size: 13, weight: .semibold))
            HStack(spacing: 28) {
                ForEach(states, id: \.rawValue) { state in
                    VStack(spacing: 8) {
                        MachineMark(state: state, progress: 0.45, size: 56)
                        MachineMark(state: state, progress: 0.45, size: 18)
                        Text(state.word).font(.system(size: 11)).foregroundStyle(.secondary)
                    }
                }
            }
        }
        .padding(28)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
