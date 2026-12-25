import Foundation

/// The progress of one `salvo up`, `salvo down`, `salvo add` or `salvo rm`, built from the
/// command's events. The views show the current step, the finished steps with
/// their details and times, and the failure with its hint.
struct OperationProgress: Equatable, Sendable {
    enum Kind: String, Sendable {
        case up, down, remove
        /// `salvo add`: a server that the user has already joins Salvo.
        case add
    }

    enum StepState: Equatable, Sendable {
        case running, done, skipped, failed
    }

    struct Step: Equatable, Identifiable, Sendable {
        var id: String
        var title: String
        var state: StepState
        var detail: String?
        var hint: String?
        var seconds: Double?
        var started: Date?
        /// The last line of output of the step, when it prints any.
        var lastLog: String?

        /// `image.recipe` belongs to the image build; `image` does not.
        var isImageBuild: Bool { id.hasPrefix("image.") }
    }

    struct Note: Equatable, Sendable {
        var text: String
        var hint: String?
        var isWarning: Bool
        /// The end of a start that did not work, though the machine is ready.
        /// Another start does it again.
        var canRetry = false
    }

    var machine: String
    var kind: Kind
    var started: Date
    /// The machine is a server of the user's own. Its `salvo up` only
    /// connects, and its `salvo rm` only takes Salvo off it.
    var existing = false
    var steps: [Step] = []
    var notes: [Note] = []
    var failure: CLIError?
    var finished: Date?
    /// When the user could log in and work. The command goes on after that.
    var ready: Date?
    /// Tool IDs with an open login, from the result of `salvo up`.
    var needLogin: [String] = []
    /// The machine ran already when `salvo up` began.
    var wasAlreadyDone = false
    /// The furthest point so far. The bar never moves back when a start
    /// turns out to have more steps than usual.
    private var reached = 0.0

    init(machine: String, kind: Kind, started: Date, existing: Bool = false) {
        self.machine = machine
        self.kind = kind
        self.started = started
        self.existing = existing || kind == .add
    }

    /// The command runs.
    var isRunning: Bool { finished == nil }
    /// The user has to wait for it. A start stops to block when the machine
    /// is ready, although the command goes on.
    var isBlocking: Bool { finished == nil && ready == nil }
    /// The machine is ready, and the command still does something behind that.
    var isFinishing: Bool { finished == nil && ready != nil }
    var succeeded: Bool { finished != nil && failure == nil }
    var failed: Bool { failure != nil }

    var current: Step? { steps.last { $0.state == .running } }

    /// One short sentence for the row and the menu bar.
    var title: String {
        if let failure { return failure.message }
        if let current, ready == nil { return current.title }
        if succeeded || ready != nil {
            switch kind {
            case .up where existing: return steps.contains { $0.id == "wake" } ? "Started" : "Connected"
            case .up: return wasAlreadyDone ? "Already running" : "Ready"
            case .down where existing: return wasAlreadyDone ? "Already off" : "Turned off"
            case .down: return wasAlreadyDone ? "Already off" : "Stopped"
            case .remove: return existing ? "Removed from Salvo" : "Deleted"
            case .add: return "Added"
            }
        }
        if let last = steps.last { return last.title }
        switch kind {
        case .up: return existing ? "Connecting" : "Starting"
        case .down: return existing ? "Turning off" : "Stopping"
        case .remove: return existing ? "Removing from Salvo" : "Deleting"
        case .add: return "Adding"
        }
    }

    /// The first start of an account builds the system image.
    var buildsImage: Bool { steps.contains { $0.isImageBuild } }

    /// A start that failed may have left a server that costs money: the
    /// clean-up did not work, or the server ran before this start.
    var mayLeaveServer: Bool {
        guard kind == .up, !existing, failed else { return false }
        if let rollback = steps.last(where: { $0.id == "rollback" }) { return rollback.state != .done }
        return steps.contains { $0.id == "server" || $0.id == "ssh" }
    }

    /// Seconds from the start to the end, or to `now` while it runs.
    func elapsed(at now: Date) -> TimeInterval {
        max(0, (finished ?? now).timeIntervalSince(started))
    }

    // MARK: Events

    mutating func apply(_ event: StepEvent, at now: Date = Date()) {
        let time = event.time.ifSet ?? now
        switch event.kind {
        case .stepStart:
            guard let id = event.step else { return }
            if let index = steps.lastIndex(where: { $0.id == id && $0.state == .running }) {
                // The same step with a new title: it reports its phase.
                if let title = event.title?.nonEmpty { steps[index].title = title }
            } else {
                steps.append(Step(id: id, title: event.title ?? id, state: .running, started: time))
            }
        case .stepDone, .stepSkip, .stepFail:
            guard let id = event.step else { return }
            let state: StepState = event.kind == .stepDone ? .done : event.kind == .stepSkip ? .skipped : .failed
            let index: Int
            if let found = steps.lastIndex(where: { $0.id == id && $0.state == .running }) {
                index = found
            } else {
                steps.append(Step(id: id, title: event.title ?? id, state: state, started: time))
                index = steps.count - 1
            }
            steps[index].state = state
            if let title = event.title?.nonEmpty { steps[index].title = title }
            steps[index].detail = event.detail?.nonEmpty
            steps[index].hint = event.hint?.nonEmpty
            steps[index].seconds = event.seconds ?? steps[index].started.map { time.timeIntervalSince($0) }
            steps[index].lastLog = nil
        case .log:
            guard let id = event.step, let index = steps.lastIndex(where: { $0.id == id }) else { return }
            steps[index].lastLog = event.detail?.nonEmpty
        case .note:
            if let text = event.detail?.nonEmpty { notes.append(Note(text: text, hint: event.hint?.nonEmpty, isWarning: false)) }
        case .warn:
            if let text = event.detail?.nonEmpty { notes.append(Note(text: text, hint: event.hint?.nonEmpty, isWarning: true)) }
        case .ready where kind == .up:
            ready = time
        default:
            break
        }
        reached = max(reached, share)
    }

    mutating func finish(error: CLIError? = nil, at now: Date = Date()) {
        finished = now
        if let error, ready != nil {
            // The machine runs, and the user may work on it already. What did
            // not work after that is a warning, not a start that failed.
            for index in steps.indices where steps[index].state == .running { steps[index].state = .failed }
            notes.append(Note(text: error.message, hint: error.hint.nonEmpty, isWarning: true, canRetry: true))
        } else if let error {
            var failure = error
            // The failed step knows the reason best when the error line is thin.
            if let step = steps.last(where: { $0.state == .failed }) {
                if failure.hint.isEmpty, let hint = step.hint { failure.hint = hint }
            }
            self.failure = failure
            for index in steps.indices where steps[index].state == .running {
                steps[index].state = .failed
            }
        } else {
            for index in steps.indices where steps[index].state == .running {
                steps[index].state = .done
            }
        }
    }

    // MARK: Ticks

    enum Tick: Equatable, Sendable {
        case done, current, pending, failed
    }

    private static let upOrder = [
        "look", "prepare", "image",
        "image.builder", "image.ssh", "image.agent", "image.recipe", "image.capture", "image.cleanup",
        "volume", "server", "ssh", "agent", "mount", "arm", "tools",
    ]
    /// Steps that every start has. The others show when they happen.
    private static let upCore: Set<String> = ["look", "prepare", "image", "volume", "server", "ssh", "mount", "arm"]
    private static let downOrder = ["stop", "delete"]
    /// `salvo add`, and `salvo up` of a server of the user's own: no image,
    /// no volume, no server to start. The agent and the watch come only when
    /// they are new.
    private static let addOrder = ["probe", "key", "ssh", "agent", "attach", "tools"]
    private static let addCore: Set<String> = ["probe", "key", "ssh", "agent", "attach"]
    /// `wake` and `boot` show when the server was off and its start command ran.
    private static let connectOrder = ["wake", "boot", "ssh", "agent", "attach", "tools"]
    private static let powerOffOrder = ["poweroff", "quiet"]
    private static let connectCore: Set<String> = ["ssh"]

    /// One mark per step of the operation, in order: a calm picture of how
    /// far it is. Steps that are not needed do not show.
    var ticks: [Tick] {
        let order: [String]
        let core: Set<String>
        switch kind {
        case .up where existing: (order, core) = (Self.connectOrder, Self.connectCore)
        case .up: (order, core) = (Self.upOrder, Self.upCore)
        case .add: (order, core) = (Self.addOrder, Self.addCore)
        case .down where existing: (order, core) = (Self.powerOffOrder, Set(Self.powerOffOrder))
        case .down: (order, core) = (Self.downOrder, Set(Self.downOrder))
        case .remove: return steps.map { $0.state == .running ? .current : $0.state == .failed ? .failed : .done }
        }
        let seen = Set(steps.map(\.id))
        var ids = order.filter { core.contains($0) || seen.contains($0) }
        if buildsImage {
            // Once the build began, all of its phases are known.
            ids = order.filter { core.contains($0) || seen.contains($0) || $0.hasPrefix("image.") && $0 != "image.agent" }
        }
        if succeeded || ready != nil { return ids.map { _ in .done } }
        let reached = steps.last(where: { order.contains($0.id) })
        let reachedIndex = reached.flatMap { ids.firstIndex(of: $0.id) } ?? -1
        return ids.enumerated().map { index, _ in
            if index < reachedIndex { return .done }
            if index > reachedIndex { return .pending }
            switch reached?.state {
            case .running: return failure == nil ? .current : .failed
            case .failed: return .failed
            default: return isRunning ? .done : (failure == nil ? .done : .failed)
            }
        }
    }

    /// The share of the steps that are done, from 0 to 1.
    var fraction: Double { succeeded || ready != nil ? 1 : reached }

    private var share: Double {
        let ticks = ticks
        guard !ticks.isEmpty else { return 0 }
        let done = ticks.filter { $0 == .done }.count
        let current = ticks.contains(.current) ? 0.5 : 0
        return min(1, (Double(done) + current) / Double(ticks.count))
    }
}

/// What a row shows while a machine changes. It comes from the app's own
/// operation, or from the `op` field when another process (a terminal, an
/// agent) started the change.
struct MachineActivity: Equatable, Sendable {
    var kind: OperationProgress.Kind
    var title: String
    var started: Date?
    var ticks: [OperationProgress.Tick]
    var failure: CLIError?
    var isRunning: Bool
    /// A step runs right now, so the title says what happens ("Starting the server").
    var stepIsRunning: Bool
    var succeeded: Bool
    var finished: Date?
    /// True when this app runs the command, so it can show every step.
    var isLocal: Bool
    var buildsImage: Bool

    init(_ progress: OperationProgress) {
        kind = progress.kind
        title = progress.title
        started = progress.started
        ticks = progress.ticks
        failure = progress.failure
        // For a row a start is over when the machine is ready.
        isRunning = progress.isBlocking
        stepIsRunning = progress.isBlocking && (progress.current != nil || progress.steps.isEmpty)
        succeeded = progress.succeeded || progress.isFinishing
        finished = progress.ready ?? progress.finished
        isLocal = true
        buildsImage = progress.buildsImage
    }

    init?(_ op: MachineOp?, existing: Bool = false) {
        guard let op, let opKind = op.kind else { return nil }
        kind = opKind == "down" ? .down : .up
        title = op.title?.nonEmpty ?? (kind == .down ? "Stopping" : existing ? "Connecting" : "Starting")
        started = op.started.ifSet
        // Another process runs it. Show its step among the usual ones.
        var probe = OperationProgress(machine: "", kind: kind, started: started ?? Date(), existing: existing)
        if let step = op.step {
            probe.steps = [.init(id: step, title: title, state: .running)]
        }
        ticks = probe.ticks
        failure = nil
        isRunning = true
        stepIsRunning = true
        succeeded = false
        finished = nil
        isLocal = false
        buildsImage = op.step?.hasPrefix("image.") ?? false
    }
}
