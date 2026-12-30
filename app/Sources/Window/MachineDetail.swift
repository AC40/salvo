import SwiftUI

/// The pages of one machine. The first one is what matters now; the others
/// hold what a person looks for once in a while.
enum MachineTab: String, CaseIterable, Hashable {
    case overview, tools, sessions, settings

    var title: String { rawValue.capitalized }

    static func all(for machine: MachineView) -> [MachineTab] {
        // Salvo knows no tools of a server that it only watches, and no
        // sessions of a server that it never rents.
        if machine.isWatchOnly { return [.overview, .settings] }
        if machine.existing { return [.overview, .tools, .settings] }
        return allCases
    }
}

/// Everything about one machine.
struct MachineDetailView: View {
    let machine: MachineView
    @State private var tab: MachineTab
    @Environment(AppModel.self) private var app

    init(machine: MachineView, tab: MachineTab = .overview) {
        self.machine = machine
        _tab = State(initialValue: tab)
    }

    private var store: Store { app.store }

    var body: some View {
        let state = store.state(of: machine)
        let tabs = MachineTab.all(for: machine)
        DetailPage {
            MachineHeader(machine: machine, state: state)
            MachineNotices(machine: machine, state: state, showsLogins: tab == .overview)
            MachineProgressCard(machine: machine)
            if state == .running {
                StartNotices(machine: machine)
                BehindLine(machine: machine)
            }
            // While it starts or stops, only that matters.
            if store.operation(of: machine.name)?.isBlocking != true {
                HStack {
                    ChoiceBar("Page of \(machine.name)", selection: $tab, options: tabs) { $0.title }
                    Spacer(minLength: 0)
                }
                .padding(.bottom, -8)
                switch tabs.contains(tab) ? tab : .overview {
                case .overview: OverviewTab(machine: machine, state: state)
                case .tools: ToolsTab(machine: machine)
                case .sessions: SessionsTab(machine: machine)
                case .settings: SettingsTab(machine: machine)
                }
            }
        }
        .navigationTitle(machine.name)
        .task(id: "\(machine.name)-\(state.rawValue)") {
            if state == .running { await store.refreshStatus(machine.name) }
            // A server of the user's own has no sizes to choose.
            guard !machine.existing else { return }
            await store.loadSizes(provider: machine.config?.provider, location: machine.config?.location, arch: machine.config?.arch)
        }
        .animation(.salvo, value: state)
    }
}

// MARK: - Header

private struct MachineHeader: View {
    let machine: MachineView
    let state: MachineState
    @Environment(AppModel.self) private var app

    var body: some View {
        HStack(alignment: .center, spacing: Space.l) {
            MachineMarkButton(machine: machine.name, state: state, progress: progressShare, size: 46)
                // The mark has air around it. Its bar stands on the edge of the cards.
                .padding(.leading, -5)
            VStack(alignment: .leading, spacing: 3) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text(machine.name)
                        .font(.pageTitle)
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .accessibilityAddTraits(.isHeader)
                    if machine.server?.spot == true || machine.config?.spot == true { Tag(text: "spot") }
                }
                Text(cli: headline, codeSize: 12.5)
                    .font(.content)
                    .foregroundStyle(state == .running || state == .off ? AnyShapeStyle(.primary) : AnyShapeStyle(state.textColor))
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                if !specLine.isEmpty {
                    Text(specLine)
                        .font(.small)
                        .monospacedDigit()
                        .foregroundStyle(Color.inkSecondary)
                        .lineLimit(1)
                }
            }
            Spacer(minLength: Space.m)
            actions
        }
        .padding(.vertical, 4)
    }

    /// The one thing to do: start it, or go on it. The rest is in the menu.
    private var actions: some View {
        HStack(spacing: 8) {
            IconMenu(systemImage: "ellipsis", width: 30, height: 30, symbolSize: 13, cornerRadius: 8, filled: true) {
                MachineMenuItems(machine: machine, showsOpenWindow: false)
            }
            .help("More actions")
            .accessibilityLabel("More actions for \(machine.name)")
            if state == .running {
                let target = app.preferences.openWith
                if !machine.existing { PrimaryMachineButton(machine: machine) }
                Button("Open \(target.title)") { app.openMachine(machine.name) }
                    .buttonStyle(.salvo())
                    .keyboardShortcut(.defaultAction)
                    .help("\(app.openTitle(target)): \(machine.name)")
            } else if app.store.operation(of: machine.name)?.isRunning == true {
                if app.store.operation(of: machine.name)?.kind == .up {
                    Button("Cancel") { app.store.cancelOperation(machine.name) }
                        .buttonStyle(.salvo(.quiet))
                        .accessibilityLabel(machine.existing ? "Cancel" : "Cancel the start of \(machine.name)")
                }
            } else {
                PrimaryMachineButton(machine: machine)
                    .keyboardShortcut(.defaultAction)
            }
        }
        .fixedSize()
    }

    /// The first sentence of the summary; the facts below say the rest. While
    /// it starts or stops, the card below says what happens right now.
    private var headline: String {
        if app.store.activity(of: machine)?.isRunning == true { return state.word }
        // The quiet line below says what installs.
        if machine.isInstallingTools, machine.activeAgents.isEmpty { return "Running. You can work on it now" }
        return machine.headline(state: state)
    }

    private var progressShare: Double? {
        guard let activity = app.store.activity(of: machine), activity.isRunning, !activity.ticks.isEmpty else { return nil }
        return (Double(activity.ticks.filter { $0 == .done }.count) + 0.5) / Double(activity.ticks.count)
    }

    /// "8 CPUs, 16 GB · € 0.030/h · daily work"
    private var specLine: String {
        // What a start gives stands below, while it is off.
        var parts: [String] = []
        if machine.existing {
            parts = [Format.shape(cpus: machine.cpus, memGb: machine.memGb), machine.serverPlace]
        } else if state != .off {
            parts = [Format.shape(cpus: machine.cpus, memGb: machine.memGb), machine.hourly.map { Format.hourly($0, machine.currency) } ?? ""]
        }
        if let note = machine.config?.note?.nonEmpty { parts.append(note) }
        return parts.filter { !$0.isEmpty }.joined(separator: " · ")
    }
}

private struct MachineNotices: View {
    let machine: MachineView
    let state: MachineState
    /// The Tools page has a button at each tool.
    var showsLogins: Bool
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        if let refusal = store.stopRefusals[machine.name] {
            Notice(kind: .question, message: refusal.message, hint: "Wait for it to finish, or stop anyway.") {
                RefusalButtons(machine: machine.name)
            }
        }
        if let error = store.actionErrors[machine.name] {
            Notice(kind: .error, message: error.message, hint: error.code == .sshNotIncluded ? "" : error.hint) {
                ActionErrorButtons(machine: machine, error: error)
            }
        }
        if state.needsAttention, let text = machine.error ?? machine.hint {
            Notice(kind: .error, message: text, hint: machine.error == nil ? "" : (machine.hint ?? ""))
        } else if let hint = machine.hint, store.operation(of: machine.name) == nil {
            Notice(kind: .info, message: hint)
        }
        ForEach(machine.status?.problems ?? [], id: \.self) { problem in
            Notice(kind: .warning, message: problem)
        }
        let logins = machine.openLogins
        if showsLogins, state == .running, !logins.isEmpty {
            Notice(
                kind: .warning,
                message: "\(ListFormatter.localizedString(byJoining: logins.map { app.toolTitle($0.id) })) \(logins.count == 1 ? "needs" : "need") a sign-in",
                inline: true
            ) {
                Button("Sign In") { app.sheet = .login(machine: machine.name) }
                    .buttonStyle(.salvo(.quiet, .small))
                    .help("You do it once. It stays with the machine.")
            }
        }
    }
}

// MARK: - Overview

private struct OverviewTab: View {
    let machine: MachineView
    let state: MachineState
    @Environment(AppModel.self) private var app

    var body: some View {
        if state == .running {
            Card(padding: 0) {
                VStack(spacing: 0) {
                    if machine.existing { ServerFacts(machine: machine) } else { SessionFacts(machine: machine) }
                    Hairline()
                    UsageCharts(machine: machine)
                }
            }
            AgentsSection(machine: machine)
            // Watching is what Salvo does for a server of the user's own. For
            // the others the section shows once there is a service in it; the
            // way to the first one is in the settings.
            if machine.existing || !(machine.services ?? []).isEmpty {
                ServicesSection(machine: machine)
            }
        } else {
            if !machine.existing {
                Card(padding: 0) { OffFacts(machine: machine) }
            }
            if machine.existing || !(machine.services ?? []).isEmpty {
                ServicesSection(machine: machine)
            }
        }
    }
}

/// The session's cost, the planned stop, and the month.
private struct SessionFacts: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        let billing = machine.status?.billing
        let kept = machine.status?.idle?.keepUntil.ifSet != nil
        Ticking(every: 15) { now in
            let outlook = IdleOutlook(machine, now: now)
            FactColumns {
                Fact("This session", caption: uptime(now)) {
                    Text(Format.money((billing?.cost ?? 0) * store.taxFactor, billing?.currency ?? machine.currency))
                        .contentTransition(.numericText())
                        .animation(.default, value: billing?.cost)
                }
                Fact(label: kept ? "Kept up" : "Stops", caption: outlook.caption) {
                    Text(outlook.figure)
                        .contentTransition(.numericText(countsDown: true))
                        .animation(.default, value: outlook.figure)
                } accessory: {
                    TextMenu(title: kept ? "Change" : "Keep up") { KeepUpItems(machine: machine) }
                        .help("Do not stop it for a while, even when it is idle")
                        .accessibilityLabel("Keep \(machine.name) up")
                }
                Fact("This month", caption: store.taxPercent > 0 ? "with \(Format.gb(store.taxPercent)) % tax" : "without tax") {
                    Text(Format.money(machine.monthCost, machine.currency))
                }
            }
        }
    }

    private func uptime(_ now: Date) -> String {
        guard let created = (machine.server?.created ?? machine.status?.created).ifSet else { return "so far" }
        return "up \(Format.uptime(now.timeIntervalSince(created)))"
    }
}

/// A server of the user's own: how long it is up, and its disk. It has no
/// price and no stop time.
private struct ServerFacts: View {
    let machine: MachineView

    var body: some View {
        let system = machine.status?.system
        Ticking(every: 30) { now in
            FactColumns {
                Fact("Up for", caption: machine.bootedAt.map { "since \(Format.sessionStart($0))" }) {
                    Text(machine.bootedAt.map { Format.uptime(now.timeIntervalSince($0)) } ?? "Not known")
                }
                Fact("Disk", caption: machine.config?.existing?.home?.nonEmpty) {
                    if let used = system?.homeUsedGb, let total = system?.homeTotalGb, total > 0 {
                        Text("\(Format.gb(used.rounded())) of \(Format.gb(total.rounded())) GB")
                    } else {
                        Text("Not known")
                    }
                }
                if let target = machine.sshTarget {
                    Fact(label: "Address", caption: "Salvo never deletes it") {
                        Text(target)
                            .font(.system(size: 13, weight: .medium, design: .monospaced))
                            .frame(height: 24)
                            .textSelection(.enabled)
                    } accessory: {
                        CopyButton(text: target, label: "Copy the address")
                    }
                }
            }
        }
    }
}

/// A machine that is off: what a start gives, what stays, what it cost.
private struct OffFacts: View {
    let machine: MachineView

    var body: some View {
        FactColumns {
            Fact("A start gives you", caption: [machine.hourly.map { Format.hourly($0, machine.currency) }, "in about a minute"].compactMap { $0 }.joined(separator: ", ")) {
                Text(Format.shape(cpus: machine.cpus, memGb: machine.memGb).nonEmpty ?? "A server")
            }
            Fact("Your files", caption: "stay on their volume") {
                Text("\(machine.config?.volumeGb ?? 40) GB")
            }
            Fact("This month", caption: machine.idleRule.trimmingSuffix(".")) {
                Text(Format.money(machine.monthCost, machine.currency))
            }
        }
    }
}

private struct UsageCharts: View {
    let machine: MachineView

    var body: some View {
        let history = machine.status?.history ?? []
        let system = machine.status?.system
        FactColumns {
            chart(
                "Processors",
                value: Format.percent(system?.cpuPercent ?? history.last?.cpu),
                points: history.map { .init(date: $0.date, value: $0.cpu ?? 0, active: $0.active ?? false) }
            )
            .help([system?.cpus.map { "\($0) CPUs" }, system?.load1.map { "load \(String(format: "%.2f", $0))" }].compactMap { $0 }.joined(separator: ", "))
            chart(
                "Memory",
                value: Format.percent(memoryPercent(system) ?? history.last?.mem),
                points: history.map { .init(date: $0.date, value: $0.mem ?? 0, active: false) }
            )
            .help(memoryDetail(system))
        }
    }

    private func chart(_ title: String, value: String, points: [HistoryChart.Point]) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(title)
                    .font(.small)
                    .foregroundStyle(Color.inkSecondary)
                Spacer(minLength: 0)
                Text(value)
                    .font(.strong)
                    .monospacedDigit()
                    .contentTransition(.numericText())
            }
            if points.count < 3 {
                Text("The last hour shows here soon.")
                    .font(.small)
                    .foregroundStyle(Color.inkTertiary)
                    .frame(maxWidth: .infinity, minHeight: 56, alignment: .leading)
            } else {
                HistoryChart(points: points, label: title)
                    .frame(height: 56)
            }
        }
        .padding(Space.l)
        .frame(maxWidth: .infinity, alignment: .topLeading)
    }

    private func memoryPercent(_ system: SystemInfo?) -> Double? {
        guard let used = system?.memUsedMb, let total = system?.memTotalMb, total > 0 else { return nil }
        return used / total * 100
    }

    private func memoryDetail(_ system: SystemInfo?) -> String {
        guard let used = system?.memUsedMb, let total = system?.memTotalMb else { return "" }
        return "\(Format.gb((used / 1024 * 10).rounded() / 10)) of \(Format.gb((total / 1024).rounded())) GB"
    }
}

/// The coding agents, those at work first. No section when there is none.
private struct AgentsSection: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @State private var showsAll = false
    private static let few = 4

    var body: some View {
        let all = machine.status?.agents ?? []
        let agents = all.filter { $0.active == true } + all.filter { $0.active != true }
        if !agents.isEmpty {
            PageSection("Coding agents") {
                Ticking(every: 30) { now in
                    CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                        ForEach(Array(agents.prefix(showsAll ? agents.count : Self.few).enumerated()), id: \.offset) { _, agent in
                            row(agent, now: now)
                        }
                        if agents.count > Self.few {
                            MoreButton(open: $showsAll, count: agents.count - Self.few)
                        }
                    }
                }
            }
        }
    }

    private func row(_ agent: AgentSession, now: Date) -> some View {
        let active = agent.active == true
        return Row(title: app.toolTitle(agent.tool), detail: agent.project, isMono: true) {
            BrandMark(id: agent.tool, size: 18, quiet: !active)
        } trailing: {
            Text(active ? "At work" : agent.lastActive.ifSet.map { Format.ago($0, from: now) } ?? "Idle")
                .font(.small)
                .monospacedDigit()
                .foregroundStyle(active ? AnyShapeStyle(Color.textRunning) : AnyShapeStyle(Color.inkSecondary))
        }
        .accessibilityElement(children: .combine)
    }
}

/// The last row of a list that shows its first few entries only.
struct MoreButton: View {
    @Binding var open: Bool
    var count: Int

    var body: some View {
        Button {
            withAnimation(.salvo) { open.toggle() }
        } label: {
            Label(open ? "Show fewer" : "Show \(count) more", systemImage: "chevron.down")
                .labelStyle(DisclosureLabel(open: open))
                .font(.small)
                .foregroundStyle(Color.inkSecondary)
                .frame(maxWidth: .infinity, minHeight: 34)
        }
        .buttonStyle(RowButtonStyle())
    }
}

// MARK: - Tools

/// The tools of the machine with their logins, and the way to change them.
private struct ToolsTab: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @State private var changes = MachineChanges()
    @State private var choosing = false

    var body: some View {
        let running = app.store.state(of: machine) == .running
        PageSection(title: "On \(machine.name)", detail: nil) {
            if choosing {
                Card {
                    ToolChips(
                        selection: Binding(
                            get: { Set(machine.config?.tools ?? []) },
                            set: { changes.apply(["tools": $0.sorted().joined(separator: ",")], to: machine.name, in: app.store) }
                        ),
                        catalog: app.store.catalog
                    )
                }
                .transition(.opacity)
            }
            ChangeAnswer(changes: changes)
            CardList(inset: Row<EmptyView, EmptyView>.textInset) {
                ForEach(tools) { tool in row(tool, running: running) }
            }
        } accessory: {
            Button(choosing ? "Done" : "Choose Tools") { withAnimation(.salvo) { choosing.toggle() } }
                .buttonStyle(.salvo(.quiet, .small))
        }
    }

    /// What the machine reported, or what it will have while nothing is known.
    private var tools: [ToolState] {
        if let known = machine.status?.tools, !known.isEmpty { return known }
        return (machine.config?.tools ?? []).map { ToolState(id: $0) }
    }

    private func row(_ tool: ToolState, running: Bool) -> some View {
        Row(title: app.toolTitle(tool.id), detail: detail(tool), selectable: true) {
            BrandMark(id: tool.id, size: 18, quiet: tool.installed == false)
        } trailing: {
            if running, tool.needsLogin, !machine.isInstallingTools {
                Button("Sign In") { app.sheet = .login(machine: machine.name, tool: tool.id) }
                    .buttonStyle(.salvo(.tinted, .small))
                    .accessibilityLabel("Sign in to \(app.toolTitle(tool.id))")
            } else if machine.isInstallingTools, tool.installed != true {
                Text("Installing")
                    .font(.small)
                    .foregroundStyle(Color.inkTertiary)
            } else if tool.installed == false {
                Text("Not installed")
                    .font(.small)
                    .foregroundStyle(Color.inkTertiary)
            } else if let version = tool.version?.nonEmpty {
                Text(version)
                    .font(.small)
                    .monospacedDigit()
                    .foregroundStyle(Color.inkTertiary)
            }
        }
        .accessibilityElement(children: .contain)
    }

    private func detail(_ tool: ToolState) -> String? {
        if tool.installed == false { return nil }
        if tool.needsLogin { return "Not signed in" }
        return tool.detail?.nonEmpty ?? (tool.loggedIn == true ? "Signed in" : nil)
    }
}

// MARK: - Sessions

private struct SessionsTab: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app

    var body: some View {
        let store = app.store
        let sessions = (store.cost?.recent ?? []).filter { $0.machine == machine.name }
        if sessions.isEmpty {
            Card {
                Text("No session in the last 30 days.")
                    .font(.content)
                    .foregroundStyle(Color.inkSecondary)
            }
        } else {
            PageSection("The last 30 days") {
                SessionList(sessions: sessions, showsMachine: false, few: 10)
            }
        }
    }
}

/// Past sessions as rows: when, how long and why it ended, what it cost.
struct SessionList: View {
    var sessions: [SessionRecord]
    var showsMachine: Bool
    var few: Int
    @Environment(AppModel.self) private var app
    @State private var showsAll = false

    var body: some View {
        let tax = app.store.taxPercent
        CardList {
            ForEach(Array(sessions.prefix(showsAll ? sessions.count : few).enumerated()), id: \.offset) { _, session in
                HStack(spacing: Space.m) {
                    if showsMachine {
                        Text(session.machine ?? "")
                            .font(.strong)
                            .lineLimit(1)
                            .frame(width: 110, alignment: .leading)
                    }
                    Text(session.start.ifSet.map(Format.sessionStart) ?? "")
                        .foregroundStyle(showsMachine ? Color.inkSecondary : Color.ink)
                        .frame(width: 150, alignment: .leading)
                    Text(session.duration.map(Format.duration) ?? "")
                        .foregroundStyle(Color.inkSecondary)
                    Spacer(minLength: 0)
                    Text(Format.money(session.cost(taxPercent: tax), session.currency))
                }
                .font(.content)
                .monospacedDigit()
                .padding(.horizontal, 14)
                .frame(height: 36)
                .help("\([session.type, Format.stopReason(session.reason)].compactMap { $0?.nonEmpty }.joined(separator: ". ")).")
                .accessibilityElement(children: .combine)
            }
            if sessions.count > few {
                MoreButton(open: $showsAll, count: sessions.count - few)
            }
        }
    }
}

// MARK: - Settings

/// One change of a machine at a time: `salvo set`, and what it answered.
@MainActor
@Observable
private final class MachineChanges {
    var error: CLIError?
    var saved: String?

    func apply(_ values: [String: String], to machine: String, in store: Store) {
        Task {
            do {
                let notes = try await store.change(machine, values)
                withAnimation(.salvo) {
                    error = nil
                    saved = notes.isEmpty ? "Saved." : "Saved. " + notes.joined(separator: " ")
                }
            } catch let failure {
                withAnimation(.salvo) { error = CLIError.from(failure) }
            }
        }
    }
}

private struct ChangeAnswer: View {
    let changes: MachineChanges

    var body: some View {
        if let error = changes.error {
            Notice(error, compact: true)
        } else if let saved = changes.saved {
            Text(cli: saved)
                .font(.small)
                .foregroundStyle(Color.inkSecondary)
                .fixedSize(horizontal: false, vertical: true)
                .transition(.opacity)
        }
    }
}

/// The machine's settings, edited in place. Each change runs `salvo set`.
private struct SettingsTab: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @State private var changes = MachineChanges()

    var body: some View {
        let store = app.store
        let config = machine.config
        ChangeAnswer(changes: changes)
        // Salvo does not size, stop or rent a server of the user's own.
        if !machine.existing {
            PageSection("Size", detail: store.state(of: machine) == .running ? "from the next start" : nil) {
                SizePicker(
                    selection: Binding(get: { config?.size ?? "" }, set: { set("size", $0) }),
                    sizes: store.catalog?.sizes ?? [],
                    offers: store.sizes(provider: config?.provider, location: config?.location, arch: config?.arch)?.sizes,
                    currency: machine.currency,
                    error: store.sizeErrors[Store.sizesKey(provider: config?.provider, location: config?.location, arch: config?.arch)]
                )
            }
        }
        CardList {
            if !machine.existing {
                Row("Stops when idle", detail: config?.alwaysOn == true ? IdleRuleMenu.detail(alwaysOn: true) : nil) {
                    IdleRuleMenu(
                        alwaysOn: Binding(get: { config?.alwaysOn ?? false }, set: { set("always_on", $0 ? "true" : "false") }),
                        minutes: Binding(get: { config?.idleMinutes ?? 30 }, set: { set("idle", "\($0)") })
                    )
                }
                Row("Spot server", detail: "Cheaper. The cloud can take it back at any time; your files stay.") {
                    RowSwitch(label: "Spot server", isOn: Binding(get: { config?.spot ?? false }, set: { set("spot", $0 ? "true" : "false") }))
                }
            } else {
                Row("Start command", detail: "Runs on this Mac when the server is off.") {
                    HStack(spacing: 8) {
                        // The server has a network card that Salvo knows: one click is enough.
                        if (config?.existing?.up ?? "").isEmpty, let mac = config?.existing?.mac?.nonEmpty {
                            Button("Use Wake-on-LAN") { set("up", "salvo wol \(mac)") }
                                .buttonStyle(.salvo(.quiet, .small))
                                .help("salvo wol \(mac)")
                        }
                        SavedField(name: "Start command", prompt: "salvo wol 00:00:5e:00:53:01", value: config?.existing?.up ?? "", mono: true) { set("up", $0) }
                    }
                }
                Row("Stop command", detail: machine.isWatchOnly ? "Runs on this Mac." : "Leave it empty to shut down over SSH.") {
                    SavedField(name: "Stop command", prompt: machine.isWatchOnly ? "None" : "systemctl poweroff", value: config?.existing?.down ?? "", mono: true) { set("down", $0) }
                }
            }
            Row("Note") {
                SavedField(name: "Note", prompt: "What it is for", value: config?.note ?? "") { set("note", $0) }
            }
        }
        if !machine.existing, (machine.services ?? []).isEmpty {
            ServicesSection(machine: machine)
        }
        DangerZone(machine: machine)
    }

    private func set(_ key: String, _ value: String) {
        changes.apply([key: value], to: machine.name, in: app.store)
    }
}

/// A text field in a row. It saves when the user presses Return or leaves it.
private struct SavedField: View {
    var name: String
    var prompt: String
    var value: String
    var mono = false
    var save: (String) -> Void
    @State private var text = ""
    @FocusState private var focused: Bool

    var body: some View {
        TextField(prompt, text: $text)
            .focused($focused)
            .salvoField(mono: mono)
            .frame(width: 260)
            .onSubmit(commit)
            .onAppear { text = value }
            .onChange(of: value) { _, new in if !focused { text = new } }
            .onChange(of: focused) { _, on in if !on { commit() } }
            .accessibilityLabel(name)
    }

    private func commit() {
        let trimmed = text.trimmingCharacters(in: .whitespaces)
        if trimmed != value { save(trimmed) }
    }
}

// MARK: - Delete

/// The last row of the settings: delete a machine, or take Salvo off a server
/// of the user's own. It asks in place.
private struct DangerZone: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @State private var confirming = false
    @State private var typed = ""
    @State private var deleting = false
    @State private var error: CLIError?

    /// Nothing is lost on a server of the user's own, so there is no name to type.
    private var needsName: Bool { !machine.existing }

    var body: some View {
        CardList {
            Row(
                machine.existing ? "Remove from Salvo" : "Delete \(machine.name)",
                detail: machine.existing
                    ? "The server and its files stay as they are."
                    : "Deletes its files too: repos that are not pushed, logins, tools."
            ) {
                if !confirming {
                    Button(machine.existing ? "Remove…" : "Delete…") { withAnimation(.salvo) { confirming = true } }
                        .buttonStyle(.salvo(.quiet, .small))
                        .accessibilityLabel(machine.existing ? "Remove \(machine.name) from Salvo" : "Delete \(machine.name)")
                }
            }
            if confirming {
                HStack(spacing: 8) {
                    if needsName {
                        TextField("Type \(machine.name) to delete it", text: $typed)
                            .salvoField()
                            .onSubmit { if canDelete { delete() } }
                            .accessibilityLabel("The machine's name")
                    } else {
                        Text("You can add it again at any time.")
                            .font(.small)
                            .foregroundStyle(Color.inkSecondary)
                    }
                    Spacer(minLength: 0)
                    Button("Cancel") {
                        withAnimation(.salvo) {
                            confirming = false
                            typed = ""
                            error = nil
                        }
                    }
                    .buttonStyle(.salvo(.quiet))
                    .keyboardShortcut(.cancelAction)
                    Button(title) { delete() }
                        .buttonStyle(.salvo(.danger))
                        .disabled(!canDelete)
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 10)
                .transition(.opacity)
            }
        }
        if let error { Notice(error, compact: true) }
    }

    private var canDelete: Bool { !deleting && (!needsName || typed == machine.name) }

    private var title: String {
        machine.existing ? (deleting ? "Removing…" : "Remove") : (deleting ? "Deleting…" : "Delete for Good")
    }

    private func delete() {
        deleting = true
        Task {
            do {
                try await app.store.delete(machine.name)
            } catch let failure {
                error = CLIError.from(failure)
            }
            deleting = false
        }
    }
}
