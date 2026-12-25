import Observation
import SwiftUI

/// The first launch: from nothing to a running machine in three screens.
/// Connect a cloud, look at the machine that Salvo suggests, start it. The
/// sign-ins of the tools come after that, and none of them has to be done now.
@MainActor
@Observable
final class Onboarding {
    enum Step: Int, Comparable {
        case connect
        /// The key of a cloud that has no login on this Mac.
        case credentials
        case machine, start
        /// One sign-in, on top of the running machine.
        case signIn

        static func < (a: Step, b: Step) -> Bool { a.rawValue < b.rawValue }
    }

    let store: Store
    let connect: CloudConnect
    var step: Step
    var draft = MachineDraft()
    /// The machine's settings are open to change.
    var customizing = false
    /// Make `ssh <machine>` work.
    var installSSH = true
    /// Teach coding agents to use Salvo.
    var installSkill = true
    /// The program in this app, to put on the PATH. Nil in the demo and in
    /// tests, which change nothing outside their folders.
    var cliURL: URL?
    private(set) var isWorking = false
    private(set) var error: CLIError?
    /// A switch that did not work. The start goes on anyway.
    private(set) var extrasWarnings: [CLIError] = []
    private(set) var created = false
    /// The logins that the start found open. The machine's own list takes
    /// over when it is there.
    var needLogin: [String] = []
    var login: LoginSession?
    /// The places of the connected cloud, to name the one of the machine.
    var locations: [CloudLocation] = []

    init(store: Store) {
        self.store = store
        connect = CloudConnect(store: store)
        step = store.accounts?.isEmpty == false ? .machine : .connect
        draft.name = Self.freeName(among: store.machines.map(\.name))
        takeDefaults()
    }

    var machineName: String { draft.name.trimmingCharacters(in: .whitespaces) }
    var progress: OperationProgress? { store.operation(of: machineName) }
    var machine: MachineView? { store.machine(machineName) }

    /// The machine runs and the user can work on it. The app's own start may
    /// still do things that nobody waits for.
    var isReady: Bool {
        guard let machine, progress?.isBlocking != true, progress?.failed != true else { return false }
        return store.state(of: machine) == .running
    }

    /// The tools that still need the user.
    var openLogins: [String] {
        // A login needs its tool. The list comes when the tools are there.
        if progress?.isFinishing == true || machine?.isInstallingTools == true { return [] }
        if let tools = machine?.status?.tools, !tools.isEmpty { return tools.filter(\.needsLogin).map(\.id) }
        return needLogin
    }

    /// "Helsinki, FI"
    var place: String { locations.first { $0.id == draft.location }?.place ?? draft.location }

    /// Which of the three marks at the top is lit.
    var position: Int {
        switch step {
        case .connect, .credentials: return 0
        case .machine: return 1
        case .start, .signIn: return 2
        }
    }

    /// "dev", or the next free name.
    nonisolated static func freeName(among taken: [String]) -> String {
        guard taken.contains("dev") else { return "dev" }
        return (2...99).lazy.map { "dev\($0)" }.first { !taken.contains($0) } ?? ""
    }

    func begin() async {
        await store.loadCatalog()
        await store.loadAccounts()
        // A cloud is connected already: go on with the machine.
        if step == .connect, store.accounts?.isEmpty == false, connect.account == nil { step = .machine }
        takeDefaults()
        if step == .machine, !draft.provider.isEmpty {
            Task { locations = (try? await store.cli.locations(account: draft.provider)) ?? [] }
        }
        if draft.name == "dev", !created { draft.name = Self.freeName(among: store.machines.map(\.name)) }
    }

    private func takeDefaults() {
        if draft.provider.isEmpty, let account = store.accounts?.first {
            draft.provider = account.name
            draft.location = account.location ?? ""
        }
        if draft.tools.isEmpty { draft.tools = Set(store.catalog?.defaultTools ?? []) }
    }

    // MARK: Connect

    /// A click on a cloud. A login on this Mac, or a cloud that needs no key,
    /// connects at once; the others ask for their key.
    func choose(_ cloud: ProviderKindInfo) async {
        connect.choose(cloud)
        if connect.detected(for: cloud) != nil {
            await connectCloud(useDetected: true)
        } else if cloud.kind == "fake" {
            // The demo cloud takes any text as its token.
            for field in cloud.fields ?? [] { connect.values[field.key] = "demo" }
            await connectCloud(useDetected: false)
        } else {
            step = .credentials
        }
    }

    func connectCloud(useDetected: Bool) async {
        guard await connect.connect(useDetected: useDetected) else {
            // The login on this Mac did not work. The key is the other way.
            if useDetected { step = .credentials }
            return
        }
        await connect.useNearestLocation()
        draft.provider = connect.account ?? draft.provider
        draft.location = connect.location
        locations = connect.locations
        step = .machine
    }

    // MARK: Start

    var canStart: Bool {
        !isWorking && !draft.provider.isEmpty && draft.isReady(existing: created ? [] : store.machines.map(\.name))
    }

    /// Makes the machine, applies the two switches, and starts it.
    func start() async {
        isWorking = true
        error = nil
        extrasWarnings = []
        defer { isWorking = false }
        do {
            if !created {
                try await store.create(draft)
                created = true
            }
        } catch {
            self.error = CLIError.from(error)
            return
        }
        if installSSH {
            do { _ = try await store.cli.sshConfig(install: true) } catch { extrasWarnings.append(CLIError.from(error)) }
        }
        if installSkill {
            // The skill tells agents to run `salvo`, so it must be on the PATH.
            if let cli = cliURL, case .missing = CLIInstaller.state(cli: cli) {
                do { try CLIInstaller.install(cli: cli) } catch { extrasWarnings.append(CLIError.from(error)) }
            }
            do { _ = try await store.cli.skill() } catch { extrasWarnings.append(CLIError.from(error)) }
        }
        step = .start
        store.start(machineName)
        await store.loadCatalog(force: true)
    }

    // MARK: Sign in

    func signIn(_ tool: String?) {
        step = .signIn
        let session = LoginSession(machine: machineName)
        login = session
        session.start(cli: store.cli, tool: tool) { [weak self] in
            guard let self else { return }
            await self.store.refreshStatus(self.machineName)
            let open = Set(session.stillOpen.map(\.id))
            self.needLogin = self.needLogin.filter(open.contains)
            // Nothing is left to read or to answer: back to the machine.
            if session.error == nil, open.isEmpty || tool.map({ !open.contains($0) }) == true, self.step == .signIn { self.step = .start }
        }
    }

    func leaveSignIn() {
        login?.cancel()
        login = nil
        step = .start
    }
}

struct OnboardingView: View {
    static let size = CGSize(width: 700, height: 600)

    var close: () -> Void
    @Environment(AppModel.self) private var app
    @State private var model: Onboarding?

    var body: some View {
        ZStack {
            if let model {
                OnboardingContent(model: model, close: close)
            }
        }
        .frame(width: Self.size.width, height: Self.size.height)
        .task {
            if model == nil {
                let model = Onboarding(store: app.store)
                model.cliURL = app.isDemo ? nil : app.cliURL
                self.model = model
                await model.begin()
            }
        }
        .onDisappear { model?.login?.cancel() }
    }
}

struct OnboardingContent: View {
    let model: Onboarding
    var close: () -> Void
    @Environment(AppModel.self) private var app

    var body: some View {
        VStack(spacing: 0) {
            top
            GeometryReader { geometry in
                ScrollView {
                    page
                        .frame(width: 440)
                        // The mark and the title stand at one height on every screen.
                        .padding(.top, model.step == .machine && model.customizing || model.step == .credentials ? Space.s : 40)
                        .padding(.bottom, Space.l)
                        .frame(maxWidth: .infinity, minHeight: geometry.size.height, alignment: .top)
                }
                .scrollBounceBehavior(.basedOnSize)
            }
            .id(model.step)
            .transition(.opacity)
            bottom
        }
        .background(alignment: .top) {
            // A little of the accent falls on the ground from above.
            RadialGradient(colors: [Color.salvoAccent.opacity(0.10), .clear], center: .top, startRadius: 0, endRadius: 420)
                .frame(height: 420)
                .ignoresSafeArea()
                .accessibilityHidden(true)
        }
        .salvoGround()
        .ignoresSafeArea()
        .animation(.easeOut(duration: 0.2), value: model.step)
        .animation(.salvo, value: model.customizing)
        .animation(.salvo, value: model.isReady)
        .onChange(of: model.progress?.needLogin) { _, tools in
            // The operation goes away a moment after its end. Keep its logins.
            if let tools, !tools.isEmpty { model.needLogin = tools }
        }
    }

    // MARK: Frame

    private var top: some View {
        HStack(spacing: 6) {
            ForEach(0..<3, id: \.self) { index in
                Capsule()
                    .fill(index == model.position ? Color.salvoAccent : Color.primary.opacity(index < model.position ? 0.35 : 0.13))
                    .frame(width: index == model.position ? 20 : 6, height: 6)
            }
        }
        .frame(maxWidth: .infinity)
        .frame(height: 48)
        .animation(.salvo, value: model.position)
        .accessibilityElement()
        .accessibilityLabel("Step \(model.position + 1) of 3")
    }

    /// The quiet ways out. The one thing to do is on the page itself.
    private var bottom: some View {
        HStack(spacing: 8) {
            switch model.step {
            case .connect:
                Button("Not Now", action: finish)
                Spacer()
                // A server that the user has already needs no cloud account.
                Button("Add an Existing Server") {
                    app.preferences.onboardingDone = true
                    close()
                    app.addServer()
                }
                .help("Salvo watches it and sets up its tools. It never deletes it.")
            case .credentials:
                Button("Back") { model.step = .connect }
                Spacer()
                Button(model.connect.isConnecting ? "Checking…" : "Connect") {
                    Task { await model.connectCloud(useDetected: false) }
                }
                .buttonStyle(.salvo())
                .keyboardShortcut(.defaultAction)
                .disabled(!model.connect.canConnect)
            case .machine:
                if model.customizing {
                    Button("Back") { model.customizing = false }
                    Spacer()
                    startButton(.regular)
                } else {
                    Button("Back") { model.step = .connect }
                    Spacer()
                }
            case .start:
                Spacer()
                if model.isReady { Button("Done", action: finish) }
            case .signIn:
                Button(model.login?.finished == true ? "Back" : "Sign In Later") { model.leaveSignIn() }
                Spacer()
            }
        }
        .buttonStyle(.salvo(.plain))
        .padding(.horizontal, 18)
        .frame(height: 56)
        .overlay(alignment: .top) { if model.step == .credentials || model.step == .machine && model.customizing { Hairline() } }
    }

    private func finish() {
        app.preferences.onboardingDone = true
        close()
    }

    private func startButton(_ size: SalvoButtonStyle.Size) -> some View {
        Button(model.isWorking ? "Making \(model.machineName)…" : "Start \(model.machineName)") {
            Task { await model.start() }
        }
        .buttonStyle(.salvo(.primary, size, wide: size == .large))
        .keyboardShortcut(.defaultAction)
        .disabled(!model.canStart)
    }

    // MARK: Pages

    @ViewBuilder
    private var page: some View {
        switch model.step {
        case .connect:
            VStack(spacing: Space.xl) {
                VStack(spacing: 0) {
                    LivingMark(size: 72).padding(.bottom, 18)
                    SetupTitle("Cloud machines that exist\nonly while you work", "Choose your cloud. It bills you; Salvo adds nothing.")
                }
                CloudList(model: model.connect) { cloud in Task { await model.choose(cloud) } }
            }
        case .credentials:
            VStack(spacing: Space.xl) {
                VStack(spacing: 14) {
                    BrandMark(id: model.connect.kind?.kind, size: 40)
                    SetupTitle("Connect \(model.connect.kind?.displayTitle ?? "your cloud")", "Salvo needs a key to make and delete servers.")
                }
                CredentialsForm(model: model.connect) { Task { await model.connectCloud(useDetected: false) } }
            }
        case .machine:
            if model.customizing { customize } else { suggestion }
        case .start:
            StartPage(model: model)
        case .signIn:
            if let session = model.login { LoginFlowView(session: session) }
        }
    }

    /// The machine that Salvo suggests, its price, and one button.
    private var suggestion: some View {
        VStack(spacing: Space.xl) {
            VStack(spacing: 0) {
                MachineMark(state: .off, size: 72).padding(.bottom, 18)
                SetupTitle("Your machine is ready to start", "Its server exists only while you work. Your files stay.")
            }
            MachineTicket(draft: model.draft, place: model.place)
            if let error = model.error { Notice(error) }
            VStack(spacing: 4) {
                startButton(.large)
                Button("Customize") { model.customizing = true }
                    .buttonStyle(.salvo(.plain))
            }
        }
    }

    private var customize: some View {
        @Bindable var model = model
        return VStack(alignment: .leading, spacing: 20) {
            Text("Customize")
                .font(.pageTitle)
                .accessibilityAddTraits(.isHeader)
            MachineDraftForm(draft: $model.draft, focusesName: false)
            PageSection("This Mac") {
                CardList {
                    Row("Make `ssh \(model.machineName)` work", detail: "Adds one line to `~/.ssh/config`. Editors then find it too.") {
                        RowSwitch(label: "Make ssh work", isOn: $model.installSSH)
                    }
                    Row("Teach coding agents to use Salvo", detail: "Installs the `salvo` command and a skill for Claude Code and Codex.") {
                        RowSwitch(label: "Teach coding agents to use Salvo", isOn: $model.installSkill)
                    }
                }
            }
            if let error = model.error { Notice(error) }
        }
    }
}

// MARK: - Parts

/// The sentence of a screen and one line under it.
struct SetupTitle: View {
    var title: String
    var detail: String

    init(_ title: String, _ detail: String) {
        self.title = title
        self.detail = detail
    }

    var body: some View {
        VStack(spacing: 8) {
            Text(title)
                .font(.hero)
                .accessibilityAddTraits(.isHeader)
            Text(cli: detail)
                .font(.system(size: 14))
                .monospacedDigit()
                .foregroundStyle(Color.inkSecondary)
        }
        .multilineTextAlignment(.center)
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: .infinity)
    }
}

/// The whole product in one mark: the server comes, works, and goes. The bar
/// under it, the volume, stays.
private struct LivingMark: View {
    var size: CGFloat
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.fixedNow) private var fixedNow
    @State private var state: MachineState = .running

    var body: some View {
        MachineMark(state: state, progress: 0.6, size: size)
            .accessibilityHidden(true)
            .task {
                guard !reduceMotion, fixedNow == nil else { return }
                let life: [(MachineState, Double)] = [(.running, 2.6), (.off, 1.6), (.starting, 1.4)]
                while !Task.isCancelled {
                    for (next, seconds) in life {
                        withAnimation(.salvo) { state = next }
                        try? await Task.sleep(for: .seconds(seconds))
                    }
                }
            }
    }
}

/// The suggested machine as one card: name, shape, place, price, tools.
private struct MachineTicket: View {
    let draft: MachineDraft
    /// "Helsinki, FI". A machine cannot move later, so the card says it.
    var place: String
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        let spec = store.catalog?.sizes?.first { $0.name == draft.size }
        let offer = store.sizes(provider: draft.provider, location: draft.location)?.sizes?.first { $0.name == draft.size }
        Card(padding: 0) {
            VStack(spacing: 0) {
                HStack(alignment: .center, spacing: Space.m) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(draft.name)
                            .font(.figure)
                        Text([Format.shape(cpus: spec?.cpus, memGb: spec?.memGb), place].filter { !$0.isEmpty }.joined(separator: " · "))
                            .font(.content)
                            .foregroundStyle(Color.inkSecondary)
                    }
                    Spacer(minLength: 0)
                    VStack(alignment: .trailing, spacing: 3) {
                        if let hourly = offer?.hourlyWithTax {
                            let currency = offer?.pick?.currency
                            Text(Format.hourly(hourly, currency).replacingOccurrences(of: "/h", with: ""))
                                .font(.figure)
                            Text("per hour")
                                .font(.content)
                                .foregroundStyle(Color.inkSecondary)
                        } else {
                            Placeholder(width: 70, height: 18)
                        }
                    }
                    .monospacedDigit()
                }
                .padding(Space.l)
                Hairline()
                HStack(spacing: Space.m) {
                    ToolMarks(tools: (store.catalog?.tools ?? []).map(\.id).filter(draft.tools.contains))
                    Spacer(minLength: 0)
                    Text(draft.alwaysOn ? "Always on" : "Stops after \(draft.idleMinutes) idle min")
                        .font(.small)
                        .monospacedDigit()
                        .foregroundStyle(Color.inkSecondary)
                }
                .padding(.horizontal, Space.l)
                .padding(.vertical, 11)
            }
        }
        .task(id: "\(draft.provider)|\(draft.location)") {
            await store.loadSizes(provider: draft.provider.nonEmpty, location: draft.location.nonEmpty)
        }
        .accessibilityElement(children: .combine)
    }
}

// MARK: - Start

private struct StartPage: View {
    let model: Onboarding
    @Environment(AppModel.self) private var app

    var body: some View {
        let progress = model.progress
        VStack(spacing: Space.xl) {
            VStack(spacing: 0) {
                MachineMark(
                    state: progress?.failed == true ? .error : model.isReady ? .running : progress == nil ? .off : .starting,
                    progress: progress?.fraction,
                    size: 72
                )
                .padding(.bottom, 18)
                SetupTitle(title(progress), detail(progress))
            }
            if model.isReady {
                ready
            } else if let progress {
                if let failure = progress.failure {
                    failed(failure)
                } else {
                    VStack(spacing: Space.m) {
                        StepSentence(progress: progress)
                        ProgressBlock(progress: progress, showsSentence: false)
                    }
                }
            } else {
                Button("Start \(model.machineName)") { app.store.start(model.machineName) }
                    .buttonStyle(.salvo(.primary, .large, wide: true))
            }
            ForEach(Array(model.extrasWarnings.enumerated()), id: \.offset) { _, warning in
                Notice(kind: .warning, message: warning.message, hint: warning.hint, compact: true)
            }
        }
    }

    @ViewBuilder
    private var ready: some View {
        let target = app.preferences.openWith
        Button("Open \(target.title)") { app.openMachine(model.machineName) }
            .buttonStyle(.salvo(.primary, .large, wide: true))
            .keyboardShortcut(.defaultAction)
        if let error = app.store.actionErrors[model.machineName], let machine = model.machine {
            Notice(kind: .error, message: error.message, hint: error.code == .sshNotIncluded ? "" : error.hint, compact: true) {
                ActionErrorButtons(machine: machine, error: error)
            }
        }
        if let machine = model.machine {
            BehindLine(machine: machine)
            StartNotices(machine: machine)
        }
        let logins = model.openLogins
        if !logins.isEmpty {
            PageSection("Sign in, now or later") {
                CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                    ForEach(logins, id: \.self) { tool in
                        Row(title: app.toolTitle(tool), detail: nil) {
                            BrandMark(id: tool, size: 18)
                        } trailing: {
                            Button("Sign In") { model.signIn(tool) }
                                .buttonStyle(.salvo(.tinted, .small))
                                .accessibilityLabel("Sign in to \(app.toolTitle(tool))")
                        }
                    }
                }
            }
        }
    }

    @ViewBuilder
    private func failed(_ failure: CLIError) -> some View {
        VStack(alignment: .leading, spacing: Space.l) {
            if let machine = model.machine {
                Notice(kind: .error, message: failure.message, hint: failure.hint) {
                    FailureActions(machine: machine, failure: failure, kind: .up)
                }
            } else {
                Notice(failure)
            }
            if let progress = model.progress { ProgressBlock(progress: progress, showsSentence: false) }
        }
    }

    private func title(_ progress: OperationProgress?) -> String {
        let name = model.machineName
        if model.isReady { return "\(name) is running" }
        guard let progress else { return "\(name) is off" }
        return progress.failed ? "\(name) did not start" : "Starting \(name)"
    }

    private func detail(_ progress: OperationProgress?) -> String {
        if model.isReady {
            let price = model.machine?.hourly.map { Format.hourly($0, model.machine?.currency) }
            let rule = model.draft.alwaysOn ? "It runs until you stop it." : "It stops after \(model.draft.idleMinutes) idle minutes."
            return [price.map { "\($0)." }, rule].compactMap { $0 }.joined(separator: " ")
        }
        guard let progress else { return "Start it whenever you like." }
        if progress.mayLeaveServer { return "A server may still run and cost money. Try again, or stop \(model.machineName)." }
        if progress.failed { return "Nothing is left running in your cloud." }
        return progress.buildsImage
            ? "The first start builds a system image, once: about 3 minutes.\nYou can close this window; the menu bar shows the progress."
            : "This takes about a minute. You can close this window."
    }
}
