import Foundation
import Observation

/// Things that happened, for notifications.
enum StoreEvent: Equatable, Sendable {
    /// The idle watch on the server deleted the server.
    case stoppedItself(machine: String, idleMinutes: Int?, cost: Double?, currency: String?)
    case startFinished(machine: String, seconds: TimeInterval, openLogins: [String])
    case startFailed(machine: String, error: CLIError)
    /// The tools are there now, and some wait for a sign-in.
    case loginsOpen(machine: String, openLogins: [String])
    /// Salvo reached a server of the user's own again (`salvo up` on it).
    case connected(machine: String, openLogins: [String])
    case connectFailed(machine: String, error: CLIError)
    /// A server or a watched service went down, or is back.
    case alert(AlertInfo)
}

/// The app's state. One long-running `salvo watch` keeps the machines fresh;
/// every action runs one `salvo` command.
@MainActor
@Observable
final class Store {
    let cli: SalvoCLI

    // MARK: Machines

    private(set) var machines: [MachineView] = []
    /// The app has something to show: a live answer, or the list from last time.
    private(set) var hasMachines = false
    /// The list came from the CLI in this run, not from the cache on disk.
    private(set) var isLive = false
    private(set) var lastUpdate: Date?
    /// Set while `salvo watch` cannot run. The last known list stays visible.
    private(set) var connectionError: CLIError?

    /// Running and just finished starts and stops, by machine name.
    private(set) var operations: [String: OperationProgress] = [:]
    /// `salvo down` refused because work is running. The view offers "Stop anyway".
    var stopRefusals: [String: CLIError] = [:]
    /// The last failed small action (keep, open editor) of a machine.
    var actionErrors: [String: CLIError] = [:]
    /// What a start had to say besides its steps, by machine: a warning, or a
    /// step that did not work after the machine was ready. It stays until the
    /// user puts it away, or the machine stops or starts again.
    private(set) var startNotices: [String: [OperationProgress.Note]] = [:]

    // MARK: Everything else

    private(set) var catalog: Catalog?
    private(set) var catalogError: CLIError?
    private(set) var cost: CostSummary?
    private(set) var costError: CLIError?
    private(set) var accounts: [ProviderAccount]?
    private(set) var accountsError: CLIError?
    private(set) var settings: GeneralSettings?
    private(set) var doctor: DoctorResult?
    private(set) var doctorError: CLIError?
    private(set) var doctorIsRunning = false
    private(set) var sizes: [String: SizesResult] = [:]
    private(set) var sizeErrors: [String: CLIError] = [:]

    /// Called for things worth a notification.
    var onEvent: ((StoreEvent) -> Void)?
    var now: () -> Date = { Date() }
    /// The newest alert that this Mac has shown, kept between runs of the
    /// app. Nil before the first look: old alerts are then no news.
    @ObservationIgnored var seenAlert: Int64?
    @ObservationIgnored var onSeenAlert: ((Int64) -> Void)?

    @ObservationIgnored private var watchTask: Task<Void, Never>?
    @ObservationIgnored private var operationTasks: [String: Task<Void, Never>] = [:]
    @ObservationIgnored private var attention: Set<String> = []
    @ObservationIgnored private var costLoaded: Date?
    @ObservationIgnored private let cacheURL: URL?
    static let cacheQueue = DispatchQueue(label: "app.salvo.cache", qos: .utility)

    /// How often `salvo watch` looks while a window or the panel is open, and
    /// while nothing is open.
    var attentiveInterval: Duration = .seconds(3)
    var quietInterval: Duration = .seconds(20)

    init(cli: SalvoCLI, cacheURL: URL? = nil) {
        self.cli = cli
        self.cacheURL = cacheURL
        loadCache()
    }

    var taxPercent: Double { settings?.taxPercent ?? 0 }
    var taxFactor: Double { 1 + taxPercent / 100 }

    func machine(_ name: String?) -> MachineView? {
        guard let name else { return nil }
        return machines.first { $0.name == name }
    }

    // MARK: Derived state

    /// The state to show. While the app's own start or stop runs, the row
    /// changes at once and does not wait for the next look of `salvo watch`.
    func state(of machine: MachineView) -> MachineState {
        if let operation = operations[machine.name] {
            // The machine is ready: it runs, whatever the command still does.
            if operation.isFinishing { return .running }
            if operation.isRunning {
                return operation.kind == .up ? .starting : .stopping
            }
            // `salvo down` answers before the next look of `salvo watch`.
            if operation.succeeded, operation.kind != .up {
                return machine.state.hasServer || machine.state == .stopping ? .off : machine.state
            }
        }
        return machine.state
    }

    enum PrimaryAction: Equatable {
        case start, stop
        /// A server of the user's own that is on but does not let Salvo in:
        /// `salvo up` connects to it again.
        case connect
    }

    /// What the one primary button of a machine does right now, or nil
    /// while the machine changes.
    func primaryAction(for machine: MachineView) -> PrimaryAction? {
        if operations[machine.name]?.isRunning == true || machine.op != nil { return nil }
        if machine.existing {
            // An own server that is off starts only with its start command.
            // Turning it off is in its menu, not on the one button.
            switch state(of: machine) {
            case .running, .starting, .stopping: return nil
            case .off: return machine.canStart ? .start : nil
            default: return .connect
            }
        }
        switch state(of: machine) {
        case .starting, .stopping: return nil
        // A start that was cut off goes on with another start.
        case .unreachable where machine.cutOff == true: return .start
        case .running, .unreachable: return .stop
        default: return .start
        }
    }

    func activity(of machine: MachineView) -> MachineActivity? {
        if let operation = operations[machine.name] { return MachineActivity(operation) }
        return MachineActivity(machine.op, existing: machine.existing)
    }

    func operation(of name: String) -> OperationProgress? { operations[name] }

    enum Overall: Equatable {
        case idle, running, changing, attention
    }

    /// The one state that the menu bar glyph shows.
    var overall: Overall {
        if machines.contains(where: { operations[$0.name]?.isBlocking == true || state(of: $0).isChanging }) {
            return .changing
        }
        if connectionError != nil && !isLive { return .attention }
        if machines.contains(where: { state(of: $0).needsAttention || operations[$0.name]?.failed == true || $0.alarm == true || !$0.brokenServices.isEmpty }) {
            return .attention
        }
        // A server of the user's own runs all the time, and Salvo does not
        // pay for it: the glyph says "runs" only for Salvo's own machines.
        if machines.contains(where: { !$0.existing && state(of: $0) == .running }) { return .running }
        return .idle
    }

    /// Salvo's own machines that run, and cost money while they do. Servers
    /// of the user's own do not count.
    var runningCount: Int { machines.filter { !$0.existing && state(of: $0) == .running }.count }

    /// Servers of the user's own that Salvo watches.
    var watchedCount: Int { machines.filter(\.existing).count }

    /// What all running machines cost per hour, with tax. A server of the
    /// user's own has no price in Salvo.
    var hourlyBurn: Double {
        machines.filter { !$0.existing && state(of: $0).hasServer }.reduce(0) { $0 + ($1.hourly ?? 0) }
    }

    // MARK: Watching

    /// A window or the panel says that somebody looks. The watch then runs faster.
    func setAttention(_ source: String, _ on: Bool) {
        let before = !attention.isEmpty
        if on { attention.insert(source) } else { attention.remove(source) }
        if before != !attention.isEmpty, watchTask != nil {
            startWatching()
        }
    }

    func startWatching() {
        watchTask?.cancel()
        // The program starts here and not in the task: at launch, the main
        // thread has other work first, and the answer can come meanwhile.
        var first: AsyncThrowingStream<WatchUpdate, Error>? = cli.watch(interval: watchInterval)
        watchTask = Task { [weak self] in
            var failures = 0
            // A cancelled task goes through the loop once as well. Reading
            // from the stream is what ends its program.
            repeat {
                guard let self else { return }
                let updates = first ?? self.cli.watch(interval: self.watchInterval)
                first = nil
                do {
                    for try await update in updates {
                        failures = 0
                        self.apply(update.frame.machines, raw: update.raw, early: update.frame.early == true)
                        self.noticeAlerts(update.frame.alerts ?? [])
                    }
                } catch {
                    if Task.isCancelled { return }
                    failures += 1
                    self.connectionError = CLIError.from(error)
                }
                if Task.isCancelled { return }
                // `salvo watch` ended. Start it again, slower after each failure.
                let pause = failures == 0 ? 1 : min(30, 1 << min(failures, 5))
                try? await Task.sleep(for: .seconds(pause))
            } while !Task.isCancelled
        }
    }

    private var watchInterval: Duration { attention.isEmpty ? quietInterval : attentiveInterval }

    func stopWatching() {
        watchTask?.cancel()
        watchTask = nil
    }

    /// Looks once, now. After an action the app does not wait for the watch.
    func refresh() async {
        do {
            apply(try await cli.machines(), raw: nil)
        } catch {
            if !isLive { connectionError = CLIError.from(error) }
        }
    }

    /// `salvo status` fills the tool states of a running machine.
    func refreshStatus(_ name: String) async {
        guard let fresh = try? await cli.status(name), let index = machines.firstIndex(where: { $0.name == name }) else { return }
        if machines[index] != fresh { machines[index] = fresh }
    }

    private func apply(_ fresh: [MachineView], raw: Data?, early: Bool = false) {
        let previous = machines
        let wasLive = isLive
        connectionError = nil
        hasMachines = true
        if early {
            Trace.mark("early")
        } else {
            if !isLive { Trace.mark("live") }
            isLive = true
            lastUpdate = now()
        }
        // Replace only what changed, so that nothing redraws for an equal frame.
        let changed = fresh != previous
        if changed { machines = fresh }
        if wasLive { noticeChanges(from: previous, to: fresh) }
        for name in operations.keys where !fresh.contains(where: { $0.name == name }) && operations[name]?.isRunning == false {
            operations[name] = nil
        }
        if let raw, let cacheURL, changed || !wasLive {
            // In order, and not on the main thread: a frame can come every
            // few seconds, and the disk can be busy.
            Self.cacheQueue.async {
                try? FileManager.default.createDirectory(at: cacheURL.deletingLastPathComponent(), withIntermediateDirectories: true)
                try? raw.write(to: cacheURL, options: .atomic)
            }
        }
    }

    private func loadCache() {
        guard let cacheURL, let data = try? Data(contentsOf: cacheURL),
              let frame = try? SalvoJSON.decoder().decode(WatchFrame.self, from: data) else { return }
        machines = frame.machines
        hasMachines = true
        Trace.mark("cache")
    }

    /// The CLI decides what is an alert. The app shows each one once, and
    /// leaves out one from long ago, when nobody was here to show it to.
    private func noticeAlerts(_ alerts: [AlertInfo]) {
        let newest = alerts.map(\.id).max() ?? 0
        guard let seen = seenAlert else {
            seenAlert = newest
            onSeenAlert?(newest)
            return
        }
        guard newest > seen else { return }
        seenAlert = newest
        onSeenAlert?(newest)
        for alert in alerts where alert.id > seen {
            if let time = alert.time, now().timeIntervalSince(time) > 12 * 3600 { continue }
            onEvent?(.alert(alert))
        }
    }

    private func noticeChanges(from previous: [MachineView], to fresh: [MachineView]) {
        for machine in fresh {
            guard let before = previous.first(where: { $0.name == machine.name }) else { continue }
            // The tools that installed behind the user's work are there: now
            // their logins can be done.
            if before.isInstallingTools, !machine.isInstallingTools, machine.state == .running, !machine.openLogins.isEmpty {
                onEvent?(.loginsOpen(machine: machine.name, openLogins: machine.openLogins.map(\.id)))
            }
            if machine.state == .off, operations[machine.name] == nil { startNotices[machine.name] = nil }
        }
        for machine in fresh where !machine.existing {
            guard let before = previous.first(where: { $0.name == machine.name }) else { continue }
            let hadServer = before.state.hasServer && before.state != .stopping
            guard hadServer, machine.state == .off else { continue }
            // Right after a start a look from before it can still arrive.
            if operations[machine.name]?.kind == .up { continue }
            // The user's own stop, here or in a terminal, is no news.
            if operations[machine.name]?.kind == .down || before.op?.kind == "down" { continue }
            let reason = machine.lastSession?.reason
            if reason == "salvo down" { continue }
            onEvent?(.stoppedItself(
                machine: machine.name,
                idleMinutes: Format.idleMinutes(in: reason) ?? (reason == nil ? before.config?.idleMinutes : nil),
                cost: machine.lastSession.map { $0.cost(taxPercent: taxPercent) },
                currency: machine.lastSession?.currency ?? machine.currency
            ))
            Task { await loadCost(force: true) }
        }
    }

    // MARK: Start and stop

    func start(_ name: String, size: String? = nil) {
        guard operations[name]?.isRunning != true else { return }
        stopRefusals[name] = nil
        actionErrors[name] = nil
        startNotices[name] = nil
        let started = now()
        let existing = machine(name)?.existing ?? false
        operations[name] = OperationProgress(machine: name, kind: .up, started: started, existing: existing)
        operationTasks[name] = Task { [weak self] in
            guard let self else { return }
            let (events, continuation) = AsyncStream<StepEvent>.makeStream()
            let pump = Task { [weak self] in
                for await event in events {
                    guard let self else { return }
                    self.operations[name]?.apply(event, at: self.now())
                    if event.kind == .ready { self.becameReady(name, after: self.now().timeIntervalSince(started), existing: existing) }
                }
            }
            do {
                let result = try await self.cli.up(name, size: size) { continuation.yield($0) }
                continuation.finish()
                await pump.value
                self.operations[name]?.needLogin = result.needLogin ?? []
                self.operations[name]?.wasAlreadyDone = result.alreadyUp ?? false
                self.operations[name]?.finish(at: self.now())
                let wasReady = self.operations[name]?.ready != nil
                self.keepNotices(of: name)
                // The result carries the machine as it is after the start.
                if var machine = result.machine, machine.name == name, let index = self.machines.firstIndex(where: { $0.name == name }) {
                    if result.toolsInstalling == true, machine.status?.setup == nil {
                        // The install began after the server was asked.
                        var status = machine.status ?? AgentStatus()
                        status.setup = SetupInfo(phase: "running")
                        machine.status = status
                    }
                    self.machines[index] = machine
                } else {
                    await self.refresh()
                }
                if existing {
                    self.onEvent?(.connected(machine: name, openLogins: result.needLogin ?? []))
                } else if wasReady {
                    // "It is ready" was said when it was. While the tools
                    // install, their logins are not news yet.
                    if result.toolsInstalling != true, let open = result.needLogin, !open.isEmpty {
                        self.onEvent?(.loginsOpen(machine: name, openLogins: open))
                    }
                } else {
                    self.onEvent?(.startFinished(
                        machine: name,
                        seconds: self.now().timeIntervalSince(started),
                        openLogins: result.needLogin ?? []
                    ))
                }
                self.clearFinished(name, after: .seconds(6))
            } catch {
                continuation.finish()
                await pump.value
                let failure = CLIError.from(error)
                if self.operations[name]?.ready != nil {
                    // The machine runs. Only the end of the start is missing.
                    let late = failure.isCancellation
                        ? CLIError(message: "The end of the start was cut off.", hint: "The machine is ready. Finish it with another try.")
                        : failure
                    self.operations[name]?.finish(error: late, at: self.now())
                    self.keepNotices(of: name)
                    self.clearFinished(name, after: .seconds(6))
                } else if failure.isCancellation {
                    self.operations[name] = nil
                } else {
                    self.operations[name]?.finish(error: failure, at: self.now())
                    self.onEvent?(existing ? .connectFailed(machine: name, error: failure) : .startFailed(machine: name, error: failure))
                }
                await self.refresh()
            }
        }
    }

    /// The event `ready`: the row and the page change now, and do not wait
    /// for the next look.
    private func becameReady(_ name: String, after seconds: TimeInterval, existing: Bool) {
        if let index = machines.firstIndex(where: { $0.name == name }) {
            machines[index].state = .running
            machines[index].summary = "Just started."
            machines[index].hint = nil
            machines[index].op = nil
        }
        if !existing { onEvent?(.startFinished(machine: name, seconds: seconds, openLogins: [])) }
        Task { await refresh() }
    }

    private func keepNotices(of name: String) {
        let warnings = (operations[name]?.notes ?? []).filter(\.isWarning)
        startNotices[name] = warnings.isEmpty ? nil : warnings
    }

    /// The user read the notices of a start.
    func dismissStartNotices(_ name: String) { startNotices[name] = nil }

    func stop(_ name: String, force: Bool = false) {
        guard operations[name]?.isRunning != true else { return }
        startNotices[name] = nil
        stopRefusals[name] = nil
        actionErrors[name] = nil
        operations[name] = OperationProgress(machine: name, kind: .down, started: now(), existing: machine(name)?.existing ?? false)
        operationTasks[name] = Task { [weak self] in
            guard let self else { return }
            let (events, continuation) = AsyncStream<StepEvent>.makeStream()
            let pump = Task { [weak self] in
                for await event in events {
                    guard let self else { return }
                    self.operations[name]?.apply(event, at: self.now())
                }
            }
            do {
                let result = try await self.cli.down(name, force: force) { continuation.yield($0) }
                continuation.finish()
                await pump.value
                self.operations[name]?.wasAlreadyDone = result.wasOff ?? false
                self.operations[name]?.finish(at: self.now())
                async let machines: Void = self.refresh()
                async let cost: Void = self.loadCost(force: true)
                _ = await (machines, cost)
                self.clearFinished(name, after: .seconds(4))
            } catch {
                continuation.finish()
                await pump.value
                let failure = CLIError.from(error)
                if failure.isCancellation {
                    self.operations[name] = nil
                } else if !force, failure.code == .busy {
                    // Work is running. This is a question, not a failure.
                    self.operations[name] = nil
                    self.stopRefusals[name] = failure
                } else {
                    self.operations[name]?.finish(error: failure, at: self.now())
                }
                await self.refresh()
            }
        }
    }

    /// Stops a start that the user still waits for. After `ready` there is
    /// nothing to cancel, and the rest of the command must not be cut off.
    func cancelOperation(_ name: String) {
        guard operations[name]?.isFinishing != true else { return }
        operationTasks[name]?.cancel()
    }

    /// Removes the failure or the "Ready" of a finished operation.
    func dismissOperation(_ name: String) {
        if operations[name]?.isRunning == false { operations[name] = nil }
    }

    private func clearFinished(_ name: String, after delay: Duration) {
        let finished = operations[name]?.finished
        Task { [weak self] in
            try? await Task.sleep(for: delay)
            guard let self, self.operations[name]?.finished == finished, self.operations[name]?.succeeded == true else { return }
            self.operations[name] = nil
        }
    }

    // MARK: Small actions

    /// `duration` is "1h", "2h", "4h" or "off".
    func keep(_ name: String, _ duration: String) async {
        await act(on: name) {
            _ = try await self.cli.keep(name, duration)
            await self.refresh()
        }
    }

    func openInEditor(_ name: String, editor: String?) async {
        await act(on: name) {
            _ = try await self.cli.code(name, editor: editor)
        }
    }

    func makeDefault(_ name: String) async {
        await act(on: name) {
            _ = try await self.cli.setDefault(name)
            await self.refresh()
        }
    }

    private func act(on name: String, _ work: () async throws -> Void) async {
        actionErrors[name] = nil
        do {
            try await work()
        } catch {
            actionErrors[name] = CLIError.from(error)
        }
    }

    func create(_ draft: MachineDraft) async throws {
        let _: MachineChange = try await cli.new(draft)
        await refreshWithAccounts()
    }

    private func refreshWithAccounts() async {
        async let machines: Void = refresh()
        async let accounts: Void = loadAccounts()
        _ = await (machines, accounts)
    }

    /// Changes settings with `salvo set`. Returns the CLI's notes, such as
    /// "Applies at the next `salvo up`."
    @discardableResult
    func change(_ name: String, _ changes: [String: String]) async throws -> [String] {
        let result = try await cli.set(name, changes)
        if let config = result.config, let index = machines.firstIndex(where: { $0.name == name }) {
            machines[index].config = config
        }
        await refresh()
        return result.notes ?? []
    }

    // MARK: Services

    func watchService(_ name: String, _ service: String, on: Bool) async throws {
        let result = try await cli.watchService(name, service, on: on)
        guard let index = machines.firstIndex(where: { $0.name == name }) else { return }
        machines[index].services = result.services
        machines[index].config?.services = result.services?.map(\.id)
        machines[index].config?.alerts = result.alerts
    }

    func setNotifyCommand(_ command: String) async throws {
        let result = try await cli.setConfig("notify_command", command)
        settings = result.settings ?? settings
    }

    // MARK: Servers of the user's own

    /// The hosts of the user's SSH config, for the form of `salvo add`.
    func loadAddHosts() async throws -> [AddHost] {
        try await cli.addHosts()
    }

    /// Adds a server that the user has already, with `salvo add`. The steps
    /// go to `operations` like those of a start, so the panel shows them
    /// too. Returns the result with the open logins; throws the CLI's error.
    /// `onProgress` gets every state of the progress, also the last one:
    /// the list drops a failed add of a server that it does not know.
    @discardableResult
    func add(_ draft: AddServerDraft, onProgress: @escaping @MainActor @Sendable (OperationProgress) -> Void = { _ in }) async throws -> UpResult {
        let name = draft.machineName
        stopRefusals[name] = nil
        actionErrors[name] = nil
        let progress = OperationProgress(machine: name, kind: .add, started: now())
        operations[name] = progress
        onProgress(progress)
        let (events, continuation) = AsyncStream<StepEvent>.makeStream()
        let pump = Task { [weak self] in
            for await event in events {
                guard let self else { return }
                self.operations[name]?.apply(event, at: self.now())
                if let progress = self.operations[name] { onProgress(progress) }
            }
        }
        do {
            let result = try await cli.add(draft) { continuation.yield($0) }
            continuation.finish()
            await pump.value
            operations[name]?.needLogin = result.needLogin ?? []
            operations[name]?.finish(at: now())
            if let progress = operations[name] { onProgress(progress) }
            await refresh()
            if let machine = result.machine, machine.name == name, let index = machines.firstIndex(where: { $0.name == name }) {
                machines[index] = machine
            }
            clearFinished(name, after: .seconds(6))
            return result
        } catch {
            continuation.finish()
            await pump.value
            let failure = CLIError.from(error)
            if failure.isCancellation {
                operations[name] = nil
            } else {
                operations[name]?.finish(error: failure, at: now())
                if let progress = operations[name] { onProgress(progress) }
            }
            await refresh()
            throw failure
        }
    }

    func delete(_ name: String) async throws {
        operations[name] = OperationProgress(machine: name, kind: .remove, started: now(), existing: machine(name)?.existing ?? false)
        let (events, continuation) = AsyncStream<StepEvent>.makeStream()
        let pump = Task { [weak self] in
            for await event in events {
                guard let self else { return }
                self.operations[name]?.apply(event, at: self.now())
            }
        }
        do {
            _ = try await cli.remove(name) { continuation.yield($0) }
            continuation.finish()
            await pump.value
            operations[name] = nil
            await refreshWithAccounts()
        } catch {
            continuation.finish()
            await pump.value
            operations[name] = nil
            await refresh()
            throw CLIError.from(error)
        }
    }

    // MARK: Loading

    func loadCatalog(force: Bool = false) async {
        if catalog != nil && !force { return }
        do {
            catalog = try await cli.catalog()
            catalogError = nil
        } catch {
            catalogError = CLIError.from(error)
        }
    }

    func loadSettings() async {
        if let result = try? await cli.config() { settings = result.settings ?? GeneralSettings() }
    }

    func setTaxPercent(_ percent: Double) async throws {
        let text = percent == percent.rounded() ? String(Int(percent)) : String(percent)
        let result = try await cli.setConfig("tax_percent", text)
        settings = result.settings ?? settings
        async let machines: Void = refresh()
        async let cost: Void = loadCost(force: true)
        _ = await (machines, cost)
        sizes = [:]
    }

    /// The costs change slowly. Ask at most once a minute unless forced.
    func loadCost(force: Bool = false) async {
        if !force, let costLoaded, now().timeIntervalSince(costLoaded) < 60 { return }
        costLoaded = now()
        do {
            let fresh = try await cli.cost()
            if fresh != cost { cost = fresh }
            costError = nil
        } catch {
            costError = CLIError.from(error)
        }
    }

    func loadAccounts() async {
        do {
            let fresh = try await cli.providers()
            if fresh != accounts { accounts = fresh }
            accountsError = nil
        } catch {
            accountsError = CLIError.from(error)
        }
    }

    static func sizesKey(provider: String?, location: String?, arch: String? = nil) -> String {
        "\(provider ?? "")|\(location ?? "")|\(arch ?? "")"
    }

    func loadSizes(provider: String?, location: String?, arch: String? = nil, force: Bool = false) async {
        let key = Self.sizesKey(provider: provider, location: location, arch: arch)
        if sizes[key] != nil && !force { return }
        do {
            sizes[key] = try await cli.sizes(provider: provider, location: location, arch: arch)
            sizeErrors[key] = nil
        } catch {
            sizeErrors[key] = CLIError.from(error)
        }
    }

    func sizes(provider: String?, location: String?, arch: String? = nil) -> SizesResult? {
        sizes[Self.sizesKey(provider: provider, location: location, arch: arch)]
    }

    func runDoctor(fix: Bool = false) async {
        doctorIsRunning = true
        defer { doctorIsRunning = false }
        do {
            doctor = try await cli.doctor(fix: fix)
            doctorError = nil
            if fix { await loadCatalog(force: true) }
        } catch {
            doctorError = CLIError.from(error)
        }
    }

    func removeAccount(_ name: String) async throws {
        try await cli.removeProvider(name)
        await refreshWithAccounts()
    }

    /// Everything a window needs, in the background.
    func loadForWindow() {
        Task { await loadEverything() }
    }

    /// The settings, the accounts, the catalog and the costs. Each is a
    /// program of its own, so they load at the same time.
    func loadEverything() async {
        async let settings: Void = loadSettings()
        async let accounts: Void = loadAccounts()
        async let catalog: Void = loadCatalog()
        async let cost: Void = loadCost()
        _ = await (settings, accounts, catalog, cost)
    }

    // MARK: Previews and tests

    /// Puts state in place without the CLI. For previews, snapshots and tests.
    func seed(
        machines: [MachineView]? = nil,
        operations: [String: OperationProgress]? = nil,
        catalog: Catalog? = nil,
        cost: CostSummary? = nil,
        accounts: [ProviderAccount]? = nil,
        settings: GeneralSettings? = nil,
        doctor: DoctorResult? = nil,
        sizes: [String: SizesResult]? = nil,
        connectionError: CLIError? = nil
    ) {
        if let machines {
            self.machines = machines
            hasMachines = true
            isLive = connectionError == nil
        }
        if let operations { self.operations = operations }
        if let catalog { self.catalog = catalog }
        if let cost { self.cost = cost }
        if let accounts { self.accounts = accounts }
        if let settings { self.settings = settings }
        if let doctor { self.doctor = doctor }
        if let sizes { self.sizes = sizes }
        if let connectionError {
            self.connectionError = connectionError
            isLive = false
        }
    }
}
