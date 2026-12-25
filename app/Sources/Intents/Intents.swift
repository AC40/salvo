import AppIntents
import AppKit
import Foundation

// Start, stop and ask about a machine from Shortcuts, Spotlight and Siri.
// The intents use the running app's store, so the menu bar item shows the
// same progress as for a click.

struct MachineEntity: AppEntity, Sendable {
    static let typeDisplayRepresentation = TypeDisplayRepresentation(name: "Machine")
    static let defaultQuery = MachineQuery()

    var id: String
    var summary: String

    var displayRepresentation: DisplayRepresentation {
        DisplayRepresentation(title: "\(id)", subtitle: "\(summary)")
    }
}

struct MachineQuery: EntityQuery {
    @MainActor
    func entities(for identifiers: [String]) async throws -> [MachineEntity] {
        try await all().filter { identifiers.contains($0.id) }
    }

    @MainActor
    func suggestedEntities() async throws -> [MachineEntity] {
        try await all()
    }

    @MainActor
    private func all() async throws -> [MachineEntity] {
        let store = try IntentSupport.store()
        if !store.isLive { await store.refresh() }
        return store.machines.map { MachineEntity(id: $0.name, summary: $0.summary) }
    }
}

enum IntentError: Error, CustomLocalizedStringResourceConvertible {
    case notReady
    case failed(String)

    var localizedStringResource: LocalizedStringResource {
        switch self {
        case .notReady: return "Salvo is not ready yet. Open Salvo and try again."
        case .failed(let message): return "\(message)"
        }
    }
}

@MainActor
enum IntentSupport {
    static func store() throws -> Store {
        guard let store = AppDelegate.shared?.app?.store else { throw IntentError.notReady }
        return store
    }

    /// Waits until the start or stop of `machine` is over, and throws its failure.
    /// The store ignores a start while the machine stops, and a stop while it
    /// starts. The user must not hear that it worked.
    static func check(_ machine: String, isFreeFor kind: OperationProgress.Kind, in store: Store) throws {
        guard let now = store.operation(of: machine), now.isRunning, now.kind != kind else { return }
        let doing = switch now.kind {
        case .up: "starting"
        case .down: "stopping"
        case .add: "being added"
        case .remove: "being removed"
        }
        throw IntentError.failed("\(machine) is still \(doing). Try again when that is done.")
    }

    static func wait(for machine: String, in store: Store) async throws {
        while store.operation(of: machine)?.isBlocking == true {
            try await Task.sleep(for: .milliseconds(300))
        }
        if let failure = store.operation(of: machine)?.failure {
            throw IntentError.failed([failure.message, failure.hint].filter { !$0.isEmpty }.joined(separator: " "))
        }
    }
}

struct StartMachineIntent: AppIntent {
    static let title: LocalizedStringResource = "Start Machine"
    static let description = IntentDescription("Starts a Salvo machine. It comes back with the same files, logins and tools as last time.")

    @Parameter(title: "Machine")
    var machine: MachineEntity

    static var parameterSummary: some ParameterSummary {
        Summary("Start \(\.$machine)")
    }

    @MainActor
    func perform() async throws -> some IntentResult & ProvidesDialog {
        let store = try IntentSupport.store()
        if let found = store.machine(machine.id), found.existing, !found.canStart {
            throw IntentError.failed("\(machine.id) is a server of your own without a start command. Give it one on its page in Salvo.")
        }
        try IntentSupport.check(machine.id, isFreeFor: .up, in: store)
        store.start(machine.id)
        try await IntentSupport.wait(for: machine.id, in: store)
        return .result(dialog: "\(machine.id) is ready.")
    }
}

struct StopMachineIntent: AppIntent {
    static let title: LocalizedStringResource = "Stop Machine"
    static let description = IntentDescription("Stops a Salvo machine and deletes its server. The volume stays.")

    @Parameter(title: "Machine")
    var machine: MachineEntity

    @Parameter(title: "Stop Even When Work Runs", default: false)
    var force: Bool

    static var parameterSummary: some ParameterSummary {
        Summary("Stop \(\.$machine)") {
            \.$force
        }
    }

    @MainActor
    func perform() async throws -> some IntentResult & ProvidesDialog {
        let store = try IntentSupport.store()
        try IntentSupport.check(machine.id, isFreeFor: .down, in: store)
        store.stop(machine.id, force: force)
        try await IntentSupport.wait(for: machine.id, in: store)
        if let refusal = store.stopRefusals[machine.id] {
            // Work is running. Say so; the user can ask again with force.
            store.stopRefusals[machine.id] = nil
            throw IntentError.failed(refusal.message)
        }
        return .result(dialog: "\(machine.id) is off.")
    }
}

struct MachineStatusIntent: AppIntent {
    static let title: LocalizedStringResource = "Get Machine Status"
    static let description = IntentDescription("Says what a Salvo machine does right now.")

    @Parameter(title: "Machine")
    var machine: MachineEntity

    static var parameterSummary: some ParameterSummary {
        Summary("Get the status of \(\.$machine)")
    }

    @MainActor
    func perform() async throws -> some IntentResult & ReturnsValue<String> & ProvidesDialog {
        let store = try IntentSupport.store()
        await store.refresh()
        guard let found = store.machine(machine.id) else {
            throw IntentError.failed("There is no machine named \(machine.id).")
        }
        var text = "\(found.name): \(found.summary.isEmpty ? store.state(of: found).word : found.summary)"
        if store.state(of: found) == .running, !found.existing, let cost = found.status?.billing?.cost {
            text += " This session cost \(Format.money(cost * store.taxFactor, found.currency)) so far."
        }
        return .result(value: text, dialog: "\(text)")
    }
}

struct SalvoShortcuts: AppShortcutsProvider {
    static var appShortcuts: [AppShortcut] {
        AppShortcut(
            intent: StartMachineIntent(),
            phrases: ["Start a \(.applicationName) machine", "Start \(\.$machine) with \(.applicationName)"],
            shortTitle: "Start Machine",
            systemImageName: "play.fill"
        )
        AppShortcut(
            intent: StopMachineIntent(),
            phrases: ["Stop a \(.applicationName) machine", "Stop \(\.$machine) with \(.applicationName)"],
            shortTitle: "Stop Machine",
            systemImageName: "stop.fill"
        )
        AppShortcut(
            intent: MachineStatusIntent(),
            phrases: ["Get the status of a \(.applicationName) machine", "What does \(\.$machine) do in \(.applicationName)"],
            shortTitle: "Machine Status",
            systemImageName: "gauge.with.dots.needle.33percent"
        )
    }
}
