import Foundation
import Testing
@testable import Salvo

@Suite("The progress model")
struct ProgressTests {
    private func events(_ fixture: String) throws -> [StepEvent] {
        try Fixture.lines(fixture).compactMap { line in
            if case .event(let event) = try CLILineDecoder.decode(line, as: UpResult.self) { return event }
            return nil
        }
    }

    @Test("A first start from up.ndjson: steps, details, times and the image build")
    func firstStart() throws {
        let start = Date(timeIntervalSince1970: 1_797_381_297)
        var progress = OperationProgress(machine: "studio", kind: .up, started: start)
        #expect(progress.title == "Starting")
        #expect(progress.isRunning)
        #expect(progress.fraction == 0)

        let events = try events("up.ndjson")
        var fractions: [Double] = []
        var sawCurrentTitle = false
        for event in events {
            progress.apply(event)
            if event.kind == .stepStart {
                // The step that just began is the one the row shows.
                #expect(progress.current?.id == event.step)
                #expect(progress.title == event.title)
                sawCurrentTitle = true
            }
            fractions.append(progress.fraction)
        }
        #expect(sawCurrentTitle)

        // One entry per step, in the order in which the steps ended, however
        // often a step changed its title while it ran.
        let ended = events.filter { [.stepDone, .stepSkip, .stepFail].contains($0.kind) }
        #expect(progress.steps.map(\.id) == ended.compactMap(\.step))
        #expect(Set(progress.steps.map(\.id)).count == progress.steps.count)
        let retitled = Dictionary(grouping: events.filter { $0.kind == .stepStart }, by: { $0.step ?? "" }).filter { $0.value.count > 1 }
        #expect(!retitled.isEmpty, "The recording has a step that reports its phases.")
        for id in retitled.keys {
            #expect(progress.steps.filter { $0.id == id }.count == 1, "\(id) keeps one entry while its title changes.")
        }

        // A finished step carries what its last event said: the title in the
        // past tense, the detail and the time.
        for event in ended {
            let step = try #require(progress.steps.first { $0.id == event.step })
            #expect(step.title == event.title)
            #expect(step.detail == event.detail?.nonEmpty)
            #expect(step.seconds != nil)
            switch event.kind {
            case .stepDone: #expect(step.state == .done)
            case .stepSkip: #expect(step.state == .skipped)
            default: #expect(step.state == .failed)
            }
        }
        let server = try #require(progress.steps.first { $0.id == "server" })
        #expect(server.state == .done)
        #expect(server.detail?.isEmpty == false, "The server step says which server it got.")
        #expect(server.title != events.first { $0.step == "server" && $0.kind == .stepStart }?.title, "Done, the title is in the past tense.")
        #expect(progress.steps.allSatisfy { $0.state != .running })

        // This recording is a first start: it builds the image.
        #expect(progress.buildsImage)
        #expect(progress.steps.contains { $0.id == "image" && $0.state == .skipped && $0.detail != nil })
        #expect(progress.steps.contains { $0.isImageBuild && $0.state == .done })

        // It only ever moves forward.
        #expect(fractions == fractions.sorted())
        #expect((fractions.last ?? 0) > 0.8)
        #expect(progress.isRunning)

        progress.finish(at: start.addingTimeInterval(42))
        #expect(progress.succeeded)
        #expect(progress.title == "Ready")
        #expect(progress.fraction == 1)
        #expect(progress.elapsed(at: start.addingTimeInterval(500)) == 42)
        #expect(progress.ticks.count >= progress.steps.count)
        #expect(progress.ticks.allSatisfy { $0 == .done })
    }

    @Test("A later start from up-logins-open.ndjson has no image build")
    func laterStart() throws {
        var progress = OperationProgress(machine: "big", kind: .up, started: Date())
        for event in try events("up-logins-open.ndjson") { progress.apply(event) }
        #expect(!progress.buildsImage)
        #expect(progress.steps.contains { $0.id == "image" && $0.state == .done })
        #expect(progress.steps.last?.state == .done)
        progress.finish()
        #expect(progress.succeeded)
    }

    @Test("The marks show where a start is")
    func ticks() throws {
        var progress = OperationProgress(machine: "render", kind: .up, started: Date())
        #expect(progress.ticks == Array(repeating: .pending, count: 8))
        progress.apply(StepEvent(kind: .stepStart, step: "look", title: "Looking at Demo cloud"))
        #expect(progress.ticks.first == .current)
        progress.apply(StepEvent(kind: .stepDone, step: "look", title: "Looked at Demo cloud"))
        progress.apply(StepEvent(kind: .stepStart, step: "server", title: "Starting the server"))
        // look, prepare, image, volume are behind; server is now.
        #expect(progress.ticks == [.done, .done, .done, .done, .current, .pending, .pending, .pending])
        #expect(progress.title == "Starting the server")
        // A step that only some starts have gets its own mark when it shows.
        progress.apply(StepEvent(kind: .stepDone, step: "server", title: "Started the server"))
        progress.apply(StepEvent(kind: .stepStart, step: "tools", title: "Installing your tools"))
        #expect(progress.ticks.count == 9)
        #expect(progress.ticks.last == .current)
    }

    @Test("A failed step keeps its reason and its hint")
    func failure() {
        var progress = OperationProgress(machine: "studio", kind: .up, started: Date())
        progress.apply(StepEvent(kind: .stepStart, step: "server", title: "Starting the server"))
        progress.apply(StepEvent(kind: .log, step: "server", detail: "trying cx42"))
        #expect(progress.current?.lastLog == "trying cx42")
        progress.apply(StepEvent(kind: .stepFail, step: "server", title: "Starting the server", detail: "The cloud has no server of this size right now.", hint: "Try another size: salvo up studio --size l"))
        progress.apply(StepEvent(kind: .stepStart, step: "rollback", title: "Cleaning up"))
        progress.apply(StepEvent(kind: .stepDone, step: "rollback", title: "Cleaned up"))
        progress.finish(error: CLIError(message: "The cloud has no server of this size right now."))

        #expect(progress.failed)
        #expect(!progress.isRunning)
        #expect(progress.title == "The cloud has no server of this size right now.")
        #expect(progress.failure?.hint == "Try another size: salvo up studio --size l")
        let server = progress.steps.first { $0.id == "server" }
        #expect(server?.state == .failed)
        #expect(server?.detail == "The cloud has no server of this size right now.")
        #expect(progress.ticks.contains(.failed))
    }

    @Test("Notes and warnings are kept apart from the steps")
    func notes() {
        var progress = OperationProgress(machine: "studio", kind: .up, started: Date())
        progress.apply(StepEvent(kind: .note, detail: "A newer system image is ready to build."))
        progress.apply(StepEvent(kind: .warn, detail: "The volume is almost full.", hint: "Grow it: salvo set studio volume_gb=80"))
        progress.apply(StepEvent(kind: EventKind(rawValue: "confetti"), detail: "ignored"))
        #expect(progress.steps.isEmpty)
        #expect(progress.notes.count == 2)
        #expect(progress.notes[1].isWarning)
        #expect(progress.notes[1].hint?.contains("volume_gb") == true)
    }

    @Test("A stop has two steps")
    func down() {
        var progress = OperationProgress(machine: "render", kind: .down, started: Date())
        #expect(progress.ticks == [.pending, .pending])
        progress.apply(StepEvent(kind: .stepStart, step: "stop", title: "Stopping services and unmounting the volume"))
        #expect(progress.ticks == [.current, .pending])
        progress.apply(StepEvent(kind: .stepDone, step: "stop", title: "Stopped services and unmounted the volume"))
        progress.apply(StepEvent(kind: .stepStart, step: "delete", title: "Deleting the server"))
        #expect(progress.ticks == [.done, .current])
        progress.finish()
        #expect(progress.title == "Stopped")
    }

    @Test("A start that another process runs shows through the op field")
    func external() throws {
        let op = MachineOp(kind: "up", step: "ssh", title: "Waiting for the server to boot", pid: 1, started: Date(timeIntervalSince1970: 100))
        let activity = try #require(MachineActivity(op))
        #expect(activity.kind == .up)
        #expect(activity.title == "Waiting for the server to boot")
        #expect(!activity.isLocal)
        #expect(activity.ticks.filter { $0 == .current }.count == 1)
        #expect(activity.ticks.filter { $0 == .done }.count == 5)
        #expect(MachineActivity(nil) == nil)
    }

    @Test("salvo add from add.ndjson: its own steps, a note, and no image or server")
    func add() throws {
        var progress = OperationProgress(machine: "lab", kind: .add, started: Date())
        #expect(progress.existing)
        #expect(progress.title == "Adding")
        #expect(progress.ticks.count == 5, "probe, key, ssh, agent, attach")
        for event in try events("add.ndjson") { progress.apply(event) }
        progress.finish()
        #expect(progress.steps.map(\.id) == ["probe", "key", "ssh", "agent", "attach"])
        #expect(progress.ticks == Array(repeating: .done, count: 5))
        #expect(progress.fraction == 1)
        #expect(progress.title == "Added")
        #expect(progress.notes.count == 1, "Found on the server: …")
        #expect(!progress.buildsImage)
    }

    @Test("Connecting to a server of the user's own again, and removing it")
    func connect() throws {
        var progress = OperationProgress(machine: "lab", kind: .up, started: Date(), existing: true)
        #expect(progress.title == "Connecting")
        #expect(progress.ticks == [.pending], "Only ssh is sure; the agent and the tools come when needed.")
        progress.apply(StepEvent(kind: .stepStart, step: "ssh", title: "Connecting to lab"))
        #expect(progress.ticks == [.current])
        progress.apply(StepEvent(kind: .stepDone, step: "ssh", title: "Connected to lab"))
        progress.apply(StepEvent(kind: .stepStart, step: "tools", title: "Installing your tools"))
        #expect(progress.ticks == [.done, .current])
        progress.finish()
        #expect(progress.title == "Connected")

        var remove = OperationProgress(machine: "lab", kind: .remove, started: Date(), existing: true)
        #expect(remove.title == "Removing from Salvo")
        remove.finish()
        #expect(remove.title == "Removed from Salvo")

        // Another process connects: the row shows Connecting, not Starting.
        let activity = try #require(MachineActivity(MachineOp(kind: "up", step: "ssh"), existing: true))
        #expect(activity.title == "Connecting")
        #expect(activity.ticks == [.current])
    }

    @Test("A command in a hint stands apart, to copy")
    func hintCommand() {
        let sudo = "Allow it on the server, then add it again:\n  echo 'dev ALL=(ALL) NOPASSWD:ALL' | sudo tee /etc/sudoers.d/90-salvo-dev"
        let parts = AddServerFlow.splitCommand(in: sudo)
        #expect(parts.text == "Allow it on the server, then add it again:")
        #expect(parts.command == "echo 'dev ALL=(ALL) NOPASSWD:ALL' | sudo tee /etc/sudoers.d/90-salvo-dev")
        let plain = AddServerFlow.splitCommand(in: "Give the name from your SSH config, or user@address.")
        #expect(plain.command == nil)
        #expect(plain.text == "Give the name from your SSH config, or user@address.")
    }
}

extension StepEvent {
    init(kind: EventKind, step: String? = nil, title: String? = nil, detail: String? = nil, hint: String? = nil) {
        self.init(time: nil, machine: nil, kind: kind, step: step, title: title, detail: detail, hint: hint, seconds: nil)
    }
}

@Suite("The event `ready`, and the install behind it")
struct ReadyTests {
    @Test("A failed start says when a server may still cost money")
    func leftServer() {
        func failed(_ events: [StepEvent]) -> Bool {
            var progress = OperationProgress(machine: "dev", kind: .up, started: Date())
            for event in events { progress.apply(event) }
            progress.finish(error: CLIError(message: "no", hint: ""), at: Date())
            return progress.mayLeaveServer
        }
        let server = StepEvent(kind: .stepDone, step: "server")
        #expect(!failed([StepEvent(kind: .stepFail, step: "volume")]))
        #expect(failed([StepEvent(kind: .stepFail, step: "server")]), "Only the answer of the cloud may be lost.")
        #expect(!failed([server, StepEvent(kind: .stepDone, step: "rollback")]))
        #expect(failed([server, StepEvent(kind: .stepFail, step: "rollback")]))
        #expect(failed([StepEvent(kind: .stepFail, step: "ssh")]), "The server ran before this start.")
    }

    @Test("An app on its disk image may not be linked to")
    func location() {
        #expect(AppLocation.problem(URL(fileURLWithPath: "/private/var/folders/x/AppTranslocation/1/d/Salvo.app")) != nil)
        #expect(AppLocation.problem(URL(fileURLWithPath: "/Applications/Salvo.app")) == nil)
    }

    @Test("An older CLI sends no `ready`: the start blocks until the command ends")
    func withoutReady() throws {
        var progress = OperationProgress(machine: "dev", kind: .up, started: Date())
        progress.apply(StepEvent(kind: .stepStart, step: "server", title: "Starting the server"))
        #expect(progress.isBlocking)
        progress.finish()
        #expect(progress.succeeded && !progress.isBlocking && !progress.isFinishing)
        #expect(progress.ready == nil)
    }

    @Test("`ready` belongs to a start. Adding a server waits for its end")
    func readyOnlyForAStart() {
        var progress = OperationProgress(machine: "lab", kind: .add, started: Date())
        progress.apply(StepEvent(kind: .ready, title: "lab is connected"))
        #expect(progress.isBlocking)
    }

    @Test("The state of an install on the server decodes, with its failure")
    func setupStatus() throws {
        let json = #"{"name":"dev","state":"running","status":{"setup":{"phase":"failed","failed":["codex","system"],"error":"No space left on device","pid":12,"later":true}}}"#
        let machine = try SalvoJSON.decoder().decode(MachineView.self, from: Data(json.utf8))
        #expect(machine.status?.setup == SetupInfo(phase: "failed", title: nil, failed: ["codex", "system"], error: "No space left on device"))
        #expect(!machine.isInstallingTools)
        let running = #"{"name":"dev","state":"unreachable","cut_off":true,"status":{"setup":{"phase":"running","title":"Docker"}}}"#
        let other = try SalvoJSON.decoder().decode(MachineView.self, from: Data(running.utf8))
        #expect(other.installLine == "Installing your tools: Docker")
        #expect(other.cutOff == true)
    }
}
