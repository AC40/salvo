import Foundation
import Testing
@testable import Salvo

@Suite("The store")
@MainActor
struct StoreTests {
    /// A list of machines in a given state, made from the recorded list.
    static func frame(_ edit: (inout [MachineView]) -> Void = { _ in }) throws -> [MachineView] {
        let list: MachineList = try Fixture.result("ls.json")
        var machines = list.machines ?? []
        edit(&machines)
        return machines
    }

    /// One `salvo watch` line for the scripted transport.
    static func watchLine(states: [String: String] = [:], lastReason: [String: String] = [:]) throws -> String {
        // big and studio run, render is off.
        let list = try JSONSerialization.jsonObject(with: try Fixture.lines("ls.json")[0]) as! [String: Any]
        var object: [String: Any] = ["time": "2026-12-16T01:35:00+01:00"]
        var machines = (list["result"] as! [String: Any])["machines"] as! [[String: Any]]
        for index in machines.indices {
            let name = machines[index]["name"] as! String
            if let state = states[name] {
                machines[index]["state"] = state
                if state == "off" {
                    machines[index]["status"] = nil
                    machines[index]["server"] = nil
                }
            }
            if let reason = lastReason[name] {
                machines[index]["last_session"] = ["machine": name, "cost": 0.175, "cost_with_tax": 0.21, "currency": "EUR", "reason": reason]
            }
        }
        object["machines"] = machines
        return String(decoding: try JSONSerialization.data(withJSONObject: object), as: UTF8.self)
    }

    /// The limit is far away: the tests run side by side, and the snapshots
    /// keep the main thread busy for seconds.
    static func wait(_ what: String = "the state", timeout: Duration = .seconds(30), until condition: @MainActor () -> Bool) async throws {
        let clock = ContinuousClock()
        let end = clock.now + timeout
        while !condition() {
            if clock.now > end {
                Issue.record("Timed out waiting for \(what).")
                throw CancellationError()
            }
            try await Task.sleep(for: .milliseconds(5))
        }
    }

    @Test("The watch stream fills the list, and the store starts it again when it ends")
    func watching() async throws {
        let transport = ScriptedTransport()
        let first = try Self.watchLine()
        let second = try Self.watchLine(states: ["render": "running"])
        let runs = Counter()
        transport.on(["watch"]) { _ in
            // The first run ends after one line, as when the CLI is replaced.
            runs.increment() == 1
                ? .init(lines: [first])
                : .init(lines: [second], staysOpen: true)
        }
        let store = Store(cli: SalvoCLI(transport: transport))
        #expect(!store.hasMachines)
        store.startWatching()
        try await Self.wait("the first frame") { store.machines.count == 3 }
        #expect(store.isLive)
        #expect(store.machine("render")?.state == .off)
        #expect(store.overall == .running)
        try await Self.wait("the restart") { store.machine("render")?.state == .running }
        #expect(runs.value >= 2)
        #expect(transport.commands.first?.arguments == ["watch", "--interval", "20s", "--json"])
        store.stopWatching()
    }

    @Test("The watch runs faster while a window or the panel is open")
    func attention() async throws {
        let transport = ScriptedTransport()
        transport.on(["watch"], .init(lines: [try Self.watchLine()], staysOpen: true))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.startWatching()
        try await Self.wait { store.isLive }
        store.setAttention("panel", true)
        try await Self.wait("the fast watch") { transport.commands.count == 2 }
        #expect(transport.commands.last?.arguments == ["watch", "--interval", "3s", "--json"])
        store.setAttention("window", true)
        store.setAttention("panel", false)
        try await Task.sleep(for: .milliseconds(30))
        #expect(transport.commands.count == 2, "Somebody still looks, so nothing restarts.")
        store.setAttention("window", false)
        try await Self.wait("the quiet watch") { transport.commands.count == 3 }
        #expect(transport.commands.last?.arguments == ["watch", "--interval", "20s", "--json"])
        store.stopWatching()
    }

    @Test("A failing watch keeps the last list and reports the error")
    func watchFails() async throws {
        let transport = ScriptedTransport()
        transport.on(["watch"], .failure("The config file is broken.", hint: "Open ~/.config/salvo/config.toml and fix line 3."))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame())
        store.startWatching()
        try await Self.wait { store.connectionError != nil }
        #expect(store.connectionError?.hint.contains("line 3") == true)
        #expect(store.machines.count == 3, "The last known list stays.")
        store.stopWatching()
    }

    @Test("Start: the row changes at once, events build the progress, the result ends it")
    func start() async throws {
        // The recording is a start of this machine.
        let recording = try Fixture.lines("up.ndjson").map { String(decoding: $0, as: UTF8.self) }
        let up: UpResult = try Fixture.result("up.ndjson")
        let name = try #require(up.machine?.name)
        let endedSteps = try Fixture.lines("up.ndjson").compactMap { line -> String? in
            guard case .event(let event) = try CLILineDecoder.decode(line, as: UpResult.self) else { return nil }
            return [.stepDone, .stepSkip].contains(event.kind) ? event.step : nil
        }

        let transport = ScriptedTransport()
        transport.on(["up", name], .init(lines: recording, delay: .milliseconds(2), holdsLastLine: true))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame { machines in
            // Before the start the machine is off.
            guard let index = machines.firstIndex(where: { $0.name == name }) else { return }
            machines[index].state = .off
            machines[index].status = nil
            machines[index].server = nil
        })
        var events: [StoreEvent] = []
        store.onEvent = { events.append($0) }
        let before = try #require(store.machine(name))
        #expect(store.state(of: before) == .off)
        #expect(store.primaryAction(for: before) == .start)

        store.start(name)
        // No await between the click and this line: the change is immediate.
        #expect(store.state(of: before) == .starting)
        #expect(store.primaryAction(for: before) == nil)
        #expect(store.overall == .changing)
        #expect(store.activity(of: before)?.title == "Starting")

        try await Self.wait("a step") { store.operation(of: name)?.steps.count ?? 0 >= 3 }
        #expect(store.operation(of: name)?.isRunning == true)
        transport.releaseLastLine()
        try await Self.wait("the end") { store.operation(of: name)?.succeeded == true }
        let progress = try #require(store.operation(of: name))
        #expect(progress.steps.map(\.id) == endedSteps)
        #expect(progress.title == "Ready")
        // The result carries the machine as it is after the start, so the
        // store needs no second look.
        let after = try #require(store.machine(name))
        #expect(after.state == .running)
        #expect(after.status != nil)
        #expect(store.primaryAction(for: after) == .stop)
        #expect(transport.commands.map(\.arguments) == [["up", name, "--no-login", "--json"]])
        #expect(events.count == 1)
        guard case .startFinished(let machine, _, let logins) = try #require(events.first) else {
            Issue.record("Wrong event")
            return
        }
        #expect(machine == name)
        #expect(logins == (up.needLogin ?? []))
    }

    @Test("A start that fails keeps the CLI's message and hint")
    func startFails() async throws {
        let transport = ScriptedTransport()
        transport.on(["ls"], .text(try Fixture.text("ls.json")))
        transport.on(["up"], .init(
            lines: [
                #"{"event":{"kind":"step_start","step":"server","title":"Starting the server"}}"#,
                #"{"event":{"kind":"step_fail","step":"server","title":"Starting the server","detail":"No server of this size is free.","hint":"Try another size."}}"#,
            ],
            error: CLIError(message: "No server of this size is free.", hint: "Try another size.")
        ))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame())
        var events: [StoreEvent] = []
        store.onEvent = { events.append($0) }
        store.start("render", size: "xl")
        try await Self.wait { store.operation(of: "render")?.failed == true }
        #expect(store.operation(of: "render")?.failure?.hint == "Try another size.")
        #expect(store.overall == .attention)
        #expect(transport.commands.contains { $0.arguments == ["up", "render", "--no-login", "--size", "xl", "--json"] })
        #expect(events == [.startFailed(machine: "render", error: CLIError(message: "No server of this size is free.", hint: "Try another size."))])
        store.dismissOperation("render")
        #expect(store.operation(of: "render") == nil)
    }

    // MARK: The event `ready`

    /// A store whose machine `dev` is off, and a scripted start of it.
    private static func readyWorld(_ up: ScriptedTransport.Reply, after: String? = nil) throws -> (Store, ScriptedTransport) {
        let transport = ScriptedTransport()
        transport.on(["up", "dev"], up)
        // The next look can still be from before the start.
        transport.on(["ls"], .text(after ?? #"{"result":{"machines":[{"name":"dev","state":"off","summary":"Off."}]}}"#))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: [MachineView(name: "dev", state: .off, summary: "Off. It never ran.")])
        return (store, transport)
    }

    @Test("The machine is ready before the command ends: it runs, and nothing offers to cancel it")
    func readyBeforeTheEnd() async throws {
        let recording = try Fixture.lines("up-ready.ndjson").map { String(decoding: $0, as: UTF8.self) }
        let (store, transport) = try Self.readyWorld(.init(lines: recording, delay: .milliseconds(2), holdsLastLine: true))
        var events: [StoreEvent] = []
        store.onEvent = { events.append($0) }
        store.start("dev")
        #expect(store.operation(of: "dev")?.isBlocking == true)
        #expect(store.overall == .changing)

        try await Self.wait("ready") { store.operation(of: "dev")?.isFinishing == true }
        let machine = try #require(store.machine("dev"))
        #expect(store.state(of: machine) == .running)
        #expect(store.overall == .running)
        #expect(store.activity(of: machine)?.isRunning == false)
        #expect(store.activity(of: machine)?.succeeded == true)
        #expect(store.operation(of: "dev")?.title == "Ready")
        #expect(events.count == 1, "It is said once, when it is ready.")
        // The rest of the command must not be cut off.
        store.cancelOperation("dev")
        transport.releaseLastLine()

        try await Self.wait("the end") { store.operation(of: "dev")?.isRunning == false }
        let done = try #require(store.machine("dev"))
        #expect(done.isInstallingTools, "The result says that the tools install.")
        #expect(done.openLogins.isEmpty, "A login needs its tool.")
        #expect(store.operation(of: "dev")?.steps.contains { $0.id == "tools" && $0.state == .done } == true)
        #expect(store.startNotices["dev"] == nil)
        #expect(events.count == 1)
        guard case .startFinished(let name, _, let logins) = try #require(events.first) else {
            Issue.record("A start that worked is news.")
            return
        }
        #expect(name == "dev" && logins.isEmpty)
    }

    @Test("A failure after `ready` is a notice that stays, not a start that failed")
    func failureAfterReady() async throws {
        let (store, _) = try Self.readyWorld(.init(
            lines: [
                #"{"event":{"machine":"dev","kind":"step_start","step":"server","title":"Starting the server"}}"#,
                #"{"event":{"machine":"dev","kind":"step_done","step":"server","title":"Started the server"}}"#,
                #"{"event":{"machine":"dev","kind":"warn","detail":"dev cannot delete itself.","hint":"Stop it yourself: salvo down dev"}}"#,
                #"{"event":{"machine":"dev","kind":"ready","title":"dev is ready","detail":"salvo ssh dev","seconds":4.8}}"#,
                #"{"event":{"machine":"dev","kind":"step_start","step":"tools","title":"Starting the install of your tools"}}"#,
            ],
            error: CLIError(message: "The connection broke.", hint: "Try again: salvo up dev")
        ))
        var events: [StoreEvent] = []
        store.onEvent = { events.append($0) }
        store.start("dev")
        try await Self.wait("the end") { store.operation(of: "dev")?.isRunning == false }
        let operation = try #require(store.operation(of: "dev"))
        #expect(!operation.failed)
        #expect(operation.succeeded)
        #expect(store.overall != .attention)
        #expect(!events.contains { if case .startFailed = $0 { true } else { false } })
        #expect(store.startNotices["dev"]?.map(\.text) == ["dev cannot delete itself.", "The connection broke."])
        #expect(store.startNotices["dev"]?.map(\.canRetry) == [false, true])
        store.dismissOperation("dev")
        #expect(store.startNotices["dev"]?.count == 2, "The notices outlive the finished start.")
        store.dismissStartNotices("dev")
        #expect(store.startNotices["dev"] == nil)
    }

    @Test("A failure before `ready` is a start that failed, as before")
    func failureBeforeReady() async throws {
        let (store, _) = try Self.readyWorld(.init(
            lines: [#"{"event":{"machine":"dev","kind":"step_start","step":"server","title":"Starting the server"}}"#],
            error: CLIError(message: "No server is free.")
        ))
        store.start("dev")
        try await Self.wait("the end") { store.operation(of: "dev")?.isRunning == false }
        #expect(store.operation(of: "dev")?.failed == true)
        #expect(store.startNotices["dev"] == nil)
    }

    @Test("When the tools are there, their open logins are news")
    func loginsAfterTheInstall() async throws {
        func frame(_ phase: String, tools: String) -> String {
            #"{"machines":[{"name":"dev","state":"running","summary":"Installing your tools.","status":{"setup":{"phase":"\#(phase)","title":"Codex"},"tools":\#(tools)}}],"time":"2026-12-16T04:00:00Z"}"#
        }
        let transport = ScriptedTransport()
        transport.on(["watch"], .init(lines: [
            frame("running", tools: "[]"),
            frame("done", tools: #"[{"id":"claude","installed":true,"logged_in":false},{"id":"github","installed":true,"logged_in":true}]"#),
        ], delay: .milliseconds(20)))
        let store = Store(cli: SalvoCLI(transport: transport))
        var events: [StoreEvent] = []
        store.onEvent = { events.append($0) }
        store.startWatching()
        defer { store.stopWatching() }
        try await Self.wait("the logins") { !events.isEmpty }
        #expect(events.first == .loginsOpen(machine: "dev", openLogins: ["claude"]))
    }

    @Test("Stop refuses when work runs, and Stop anyway uses --force")
    func stopRefusal() async throws {
        let transport = ScriptedTransport()
        transport.on(["ls"], .text(try Fixture.text("ls.json")))
        transport.on(["cost"], .text(try Fixture.text("cost.json")))
        transport.on(["down", "studio"]) { command in
            command.arguments.contains("--force")
                ? .text(#"{"event":{"kind":"step_start","step":"stop","title":"Stopping services"}}"# + "\n" + #"{"result":{"machine":"studio","was_off":false,"seconds":1.7}}"#)
                : .init(error: CLIError(message: "studio is working: Claude Code is working in ~/dev/storefront.", hint: "Wait for it to finish, or stop anyway: salvo down studio --force", code: .busy))
        }
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame())

        store.stop("studio")
        try await Self.wait { store.stopRefusals["studio"] != nil }
        #expect(store.stopRefusals["studio"]?.message.hasPrefix("studio is working") == true)
        #expect(store.operation(of: "studio") == nil, "A refusal is a question, not a failed stop.")
        #expect(store.overall == .running)

        store.stop("studio", force: true)
        #expect(store.stopRefusals["studio"] == nil)
        try await Self.wait { store.operation(of: "studio")?.succeeded == true }
        #expect(transport.commands.contains { $0.arguments == ["down", "studio", "--force", "--json"] })
        #expect(store.state(of: try #require(store.machine("studio"))) == .off)
    }

    @Test("Only the code makes a refusal. The words of the hint do not.")
    func refusalNeedsCode() async throws {
        let transport = ScriptedTransport()
        transport.on(["ls"], .text(try Fixture.text("ls.json")))
        transport.on(["down"], .failure("The cloud did not answer.", hint: "Try again, or stop anyway: salvo down studio --force"))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame())
        store.stop("studio")
        try await Self.wait { store.operation(of: "studio")?.failed == true }
        #expect(store.stopRefusals["studio"] == nil)
        #expect(store.operation(of: "studio")?.failure?.message == "The cloud did not answer.")
    }

    @Test("A machine that stopped itself is news; a stop by the user is not")
    func stoppedItself() async throws {
        let transport = ScriptedTransport()
        transport.on(["cost"], .text(try Fixture.text("cost.json")))
        transport.on(["watch"], .init(
            lines: [
                try Self.watchLine(),
                try Self.watchLine(states: ["studio": "off", "big": "off"], lastReason: ["studio": "idle 30 min", "big": "salvo down"]),
            ],
            delay: .milliseconds(5),
            staysOpen: true
        ))
        let store = Store(cli: SalvoCLI(transport: transport))
        var events: [StoreEvent] = []
        store.onEvent = { events.append($0) }
        store.startWatching()
        try await Self.wait { store.machine("studio")?.state == .off }
        #expect(events == [.stoppedItself(machine: "studio", idleMinutes: 30, cost: 0.21, currency: "EUR")])
        store.stopWatching()
    }

    @Test("Each alert shows once, and old ones not at all")
    func alerts() async throws {
        func frame(_ alerts: [(Int, String)]) throws -> String {
            var object = try #require(JSONSerialization.jsonObject(with: Data(try Self.watchLine().utf8)) as? [String: Any])
            object["alerts"] = alerts.map { ["id": $0.0, "time": $0.1, "kind": "service_down", "machine": "studio", "service": "tailscaled", "title": "Tailscale on studio is down", "text": "Stopped."] as [String: Any] }
            return String(decoding: try JSONSerialization.data(withJSONObject: object), as: UTF8.self)
        }
        let old = "2026-12-22T01:00:00Z", fresh = "2026-12-22T19:59:00Z"
        let transport = ScriptedTransport()
        transport.on(["watch"], .init(lines: [
            try frame([(5, fresh)]),
            try frame([(5, fresh), (6, old), (7, fresh)]),
            try frame([(5, fresh), (6, old), (7, fresh)]),
        ], delay: .milliseconds(3), staysOpen: true))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.now = { ISO8601DateFormatter().date(from: "2026-12-22T20:00:00Z")! }
        var shown: [Int64] = [], saved: [Int64] = []
        store.onEvent = { if case .alert(let alert) = $0 { shown.append(alert.id) } }
        store.onSeenAlert = { saved.append($0) }
        store.startWatching()
        try await Self.wait { store.seenAlert == 7 }
        try await Task.sleep(for: .milliseconds(40))
        #expect(shown == [7], "5 was there before the first look, 6 is from long ago.")
        #expect(saved == [5, 7])
        store.stopWatching()
    }

    @Test("A watched service that is down needs attention")
    func brokenService() async throws {
        let transport = ScriptedTransport()
        transport.on(["services", "add"], .text(#"{"result": {"machine": "studio", "alerts": true, "services": [{"id": "user:rex", "title": "rex", "state": "down", "detail": "crashed"}]}}"#))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame())
        #expect(store.overall != .attention)
        try await store.watchService("studio", "user:rex", on: true)
        #expect(transport.commands.last?.arguments == ["services", "add", "studio", "user:rex", "--json"])
        #expect(store.machine("studio")?.config?.alerts == true)
        #expect(store.machine("studio")?.brokenServices.map(\.brand) == ["rex"])
        #expect(store.overall == .attention)
    }

    @Test("An equal frame changes nothing, so no view redraws")
    func noFlicker() async throws {
        let transport = ScriptedTransport()
        let line = try Self.watchLine()
        transport.on(["watch"], .init(lines: [line, line, line], delay: .milliseconds(3), staysOpen: true))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.startWatching()
        try await Self.wait { store.isLive }
        let changes = Counter()
        func observe() {
            withObservationTracking { _ = store.machines } onChange: {
                changes.increment()
            }
        }
        observe()
        try await Task.sleep(for: .milliseconds(60))
        #expect(changes.value == 0)
        store.stopWatching()
    }

    @Test("The early line of the watch shows the machines and does not count as live")
    func earlyLine() async throws {
        let transport = ScriptedTransport()
        let line = try #require(try Fixture.lines("watch.ndjson").first)
        let text = String(decoding: line, as: UTF8.self)
        let early = "{\"alerts\":[],\"early\":true," + text.dropFirst(text.distance(from: text.startIndex, to: text.range(of: "\"machines\":")!.lowerBound))
        transport.on(["watch"], ScriptedTransport.Reply(lines: [early], staysOpen: true))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.startWatching()
        try await Self.wait("the early line") { store.hasMachines }
        #expect(!store.machines.isEmpty)
        #expect(!store.isLive)
        #expect(store.lastUpdate == nil)
        store.stopWatching()
        transport.on(["watch"], ScriptedTransport.Reply(lines: [early, text], staysOpen: true))
        store.startWatching()
        try await Self.wait("the full line") { store.isLive }
        store.stopWatching()
    }

    @Test("The last list comes back from disk before the CLI answers")
    func cache() async throws {
        let cache = FileManager.default.temporaryDirectory.appendingPathComponent("salvo-test-\(UUID().uuidString)/machines.json")
        defer { try? FileManager.default.removeItem(at: cache.deletingLastPathComponent()) }
        let transport = ScriptedTransport()
        transport.on(["watch"], .init(lines: [try Self.watchLine()], staysOpen: true))
        let first = Store(cli: SalvoCLI(transport: transport), cacheURL: cache)
        #expect(!first.hasMachines)
        first.startWatching()
        try await Self.wait { first.isLive }
        try await Self.wait("the cache file") { FileManager.default.fileExists(atPath: cache.path) }
        first.stopWatching()

        let second = Store(cli: SalvoCLI(transport: ScriptedTransport()), cacheURL: cache)
        #expect(second.hasMachines)
        #expect(!second.isLive)
        #expect(second.machines.map(\.name) == ["big", "studio", "render"])
    }

    @Test("Keep, settings and costs go through the right commands")
    func commands() async throws {
        let transport = ScriptedTransport()
        transport.on(["ls"], .text(try Fixture.text("ls.json")))
        transport.on(["keep"], .text(try Fixture.text("keep.json")))
        transport.on(["set"], .text(try Fixture.text("set.json")))
        transport.on(["cost"], .text(try Fixture.text("cost.json")))
        transport.on(["code"], .failure("Editors reach a machine through your SSH config, and Salvo is not in it yet.", hint: "Run once: salvo ssh-config --install"))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame())

        await store.keep("studio", "2h")
        #expect(transport.commands.contains { $0.arguments == ["keep", "studio", "2h", "--json"] })
        #expect(store.actionErrors["studio"] == nil)

        let notes = try await store.change("studio", ["idle": "45", "always_on": "false"])
        #expect(notes == ["Applies at the next `salvo up`."])
        #expect(transport.commands.contains { $0.arguments == ["set", "studio", "always_on=false", "idle=45", "--json"] })

        await store.loadCost()
        await store.loadCost()
        #expect(transport.commands.filter { $0.arguments.first == "cost" }.count == 1, "Costs are asked for once a minute at most.")
        #expect(store.cost?.sessions == 1)

        await store.openInEditor("studio", editor: "zed")
        #expect(transport.commands.contains { $0.arguments == ["code", "studio", "--editor", "zed", "--json"] })
        #expect(store.actionErrors["studio"]?.hint == "Run once: salvo ssh-config --install")
    }

    @Test("A secret goes to standard input, never into the arguments")
    func secrets() async throws {
        let transport = ScriptedTransport()
        transport.on(["provider", "add"], .text(try Fixture.text("provider-add.json")))
        let cli = SalvoCLI(transport: transport)

        // One secret takes all of standard input, so a key file keeps its lines.
        let key = "{\n  \"type\": \"service_account\",\n  \"private_key\": \"-----BEGIN-----\"\n}"
        _ = try await cli.addProvider(
            kind: "gcp",
            fields: [(key: "project_id", value: "salvo-123", secret: false), (key: "service_account_json", value: key, secret: true), (key: "empty", value: "", secret: true)],
            location: "europe-west4-a"
        )
        let one = try #require(transport.commands.last)
        #expect(one.arguments == ["provider", "add", "gcp", "--field", "project_id=salvo-123", "--field", "service_account_json=-", "--location", "europe-west4-a", "--json"])
        #expect(one.input == key)
        #expect(!one.arguments.joined().contains("private_key"))

        // Several secrets take one line each, in the order of the flags.
        _ = try await cli.addProvider(
            kind: "azure",
            fields: [(key: "client_secret", value: "first-secret", secret: true), (key: "tenant_id", value: "t-1", secret: false), (key: "other_secret", value: "second\nsecret", secret: true)]
        )
        let two = try #require(transport.commands.last)
        #expect(two.arguments == ["provider", "add", "azure", "--field", "client_secret=-", "--field", "tenant_id=t-1", "--field", "other_secret=-", "--json"])
        #expect(two.input == "first-secret\nsecond secret\n")
        #expect(!two.arguments.joined().contains("secret\n") && !two.arguments.joined().contains("first-secret"))

        // No secret at all: nothing goes to standard input.
        _ = try await cli.addProvider(kind: "azure", fields: [(key: "subscription_id", value: "s-1", secret: false)])
        #expect(transport.commands.last?.input == nil)
    }

    @Test("The new machine form turns into salvo new")
    func draft() {
        var draft = MachineDraft(name: " render2 ", provider: "demo", location: "demo2", size: "l", idleMinutes: 15, tools: ["github", "claude"])
        #expect(draft.arguments == ["new", "render2", "--size", "l", "--provider", "demo", "--location", "demo2", "--idle", "15", "--tools", "claude,github"])
        draft.alwaysOn = true
        draft.spot = true
        draft.volumeGb = 80
        #expect(draft.arguments == ["new", "render2", "--size", "l", "--provider", "demo", "--location", "demo2", "--always-on", "--spot", "--volume", "80", "--tools", "claude,github"])
        #expect(draft.isReady(existing: ["studio"]))
        #expect(!draft.isReady(existing: ["render2"]))
        draft.name = "My Machine"
        #expect(draft.nameProblem(existing: []) != nil)
        // The same rule as in the command line tool.
        for name in ["2fast", "-a", "a-", "builder-1", "my-home", String(repeating: "a", count: 25)] {
            draft.name = name
            #expect(draft.nameProblem(existing: []) != nil, "\(name)")
        }
        draft.name = String(repeating: "a", count: 24)
        #expect(draft.nameProblem(existing: []) == nil)
        draft.name = ""
        #expect(!draft.isReady(existing: []))
    }

    @Test("The form for a server of the user's own turns into salvo add")
    func addDraft() {
        var draft = AddServerDraft(host: " lab ", name: "lab")
        #expect(draft.arguments == ["add", "lab", "--name", "lab", "--no-login"], "Without a choice the CLI picks the tools.")
        draft.tools = .none
        #expect(draft.arguments == ["add", "lab", "--name", "lab", "--no-login", "--watch-only"])
        draft.tools = .chosen(["github", "claude"])
        draft.note = "the GPU box"
        #expect(draft.arguments == ["add", "lab", "--name", "lab", "--no-login", "--tools", "claude,github", "--note", "the GPU box"])
        draft.tools = .chosen([])
        #expect(draft.arguments.contains("--no-tools"))
        #expect(draft.isReady(existing: ["dev"]))
        #expect(!draft.isReady(existing: ["lab"]))
        draft.host = "me @box"
        #expect(draft.hostProblem != nil)
        // The same rule as the CLI's SuggestName.
        #expect(AddServerDraft.suggestedName(for: "me@Work_Box.example.com") == "work-box")
        #expect(AddServerDraft.suggestedName(for: "203.0.113.7") == "server-203")
        #expect(AddServerDraft.suggestedName(for: "lab") == "lab")
    }

    @Test("A server of the user's own costs nothing in Salvo and is never stopped")
    func existingServer() async throws {
        let existing: MachineList = try Fixture.result("ls-existing.json")
        let lab = try #require(existing.machines?.first)
        let transport = ScriptedTransport()
        let store = Store(cli: SalvoCLI(transport: transport))
        // Only the server of the user's own runs: the glyph does not say
        // "runs", and the panel counts nothing that costs money.
        store.seed(machines: [lab] + (try Self.frame { machines in
            for index in machines.indices {
                machines[index].state = .off
                machines[index].status = nil
                machines[index].server = nil
            }
        }))
        #expect(store.state(of: lab) == .running)
        #expect(store.overall == .idle)
        #expect(store.runningCount == 0)
        #expect(store.watchedCount == 1)
        #expect(store.hourlyBurn == 0)
        #expect(store.primaryAction(for: lab) == nil, "No Stop for a server of the user's own.")

        // With a paid machine running too, only that one counts.
        let paid = try Self.frame()
        store.seed(machines: [lab] + paid)
        let paidBurn = paid.filter { $0.state.hasServer }.reduce(0) { $0 + ($1.hourly ?? 0) }
        #expect(store.runningCount == paid.filter { $0.state == .running }.count)
        #expect(abs(store.hourlyBurn - paidBurn) < 0.000_001)
        #expect(store.overall == .running)

        // It does not answer: it needs attention, and the button connects again.
        var lost = lab
        lost.state = .unreachable
        lost.hint = "Check that `ssh lab` works. Salvo does not start a server of your own."
        store.seed(machines: [lost])
        #expect(store.overall == .attention)
        #expect(store.primaryAction(for: lost) == .connect)

        // Connect again is `salvo up`, and it reports `connected`, not a start.
        let recording = try Fixture.lines("add.ndjson").map { String(decoding: $0, as: UTF8.self) }
        transport.on(["up", "lab"], .init(lines: recording))
        var events: [StoreEvent] = []
        store.onEvent = { events.append($0) }
        store.start("lab")
        #expect(store.activity(of: lost)?.title == "Connecting")
        try await Self.wait("the end") { store.operation(of: "lab")?.succeeded == true }
        #expect(store.operation(of: "lab")?.title == "Connected")
        #expect(transport.commands.last?.arguments == ["up", "lab", "--no-login", "--json"])
        guard case .connected(let machine, let logins) = try #require(events.first) else {
            Issue.record("Wrong event: \(events)")
            return
        }
        #expect(machine == "lab")
        #expect(logins == ["t3"])
    }

    @Test("salvo add: its steps go to the operations, and the result brings the server")
    func add() async throws {
        let recording = try Fixture.lines("add.ndjson").map { String(decoding: $0, as: UTF8.self) }
        let transport = ScriptedTransport()
        transport.on(["add", "lab"], .init(lines: recording, delay: .milliseconds(1)))
        transport.on(["ls"], .text(try Fixture.text("ls-existing.json")))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: [])
        let seen = Collected<OperationProgress>()
        let result = try await store.add(AddServerDraft(host: "lab", name: "lab")) { seen.values.append($0) }
        #expect(result.needLogin == ["t3"])
        #expect(seen.values.first?.kind == .add)
        #expect(seen.values.last?.succeeded == true)
        #expect(seen.values.last?.needLogin == ["t3"])
        #expect(store.machine("lab")?.existing == true)
        #expect(transport.commands.first?.arguments == ["add", "lab", "--name", "lab", "--no-login", "--json"])

        // A failure keeps its message and hint, and the caller sees the failed step.
        transport.on(["add", "nas"], .init(
            lines: [
                #"{"event":{"kind":"step_start","step":"probe","machine":"nas","title":"Logging in with your SSH config"}}"#,
                #"{"event":{"kind":"step_fail","step":"probe","machine":"nas","title":"Logging in with your SSH config","detail":"dev may not use sudo without a password on nas."}}"#,
            ],
            error: CLIError(message: "dev may not use sudo without a password on nas.", hint: "Allow it on the server, then add it again:\n  echo 'dev ALL=(ALL) NOPASSWD:ALL' | sudo tee /etc/sudoers.d/90-salvo-dev")
        ))
        let failed = Collected<OperationProgress>()
        await #expect(throws: CLIError.self) {
            try await store.add(AddServerDraft(host: "nas", name: "nas")) { failed.values.append($0) }
        }
        let last = failed.values.last
        #expect(last?.failed == true)
        #expect(last?.steps.last?.state == .failed)
        #expect(last?.failure?.hint.contains("NOPASSWD") == true)
    }

    @Test("Cancelling a task ends the command")
    func cancel() async throws {
        let transport = ScriptedTransport()
        transport.on(["up"], .init(lines: [#"{"event":{"kind":"step_start","step":"server","title":"Starting the server"}}"#], staysOpen: true))
        transport.on(["ls"], .text(try Fixture.text("ls.json")))
        let store = Store(cli: SalvoCLI(transport: transport))
        store.seed(machines: try Self.frame())
        store.start("render")
        try await Self.wait { store.operation(of: "render")?.current != nil }
        store.cancelOperation("render")
        try await Self.wait("the cancel") { store.operation(of: "render") == nil }
    }
}

/// Values that a main actor closure collects.
@MainActor
final class Collected<Value> {
    var values: [Value] = []
}

/// A counter that closures on any thread can use.
final class Counter: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0

    @discardableResult
    func increment() -> Int {
        lock.lock()
        defer { lock.unlock() }
        count += 1
        return count
    }

    var value: Int {
        lock.lock()
        defer { lock.unlock() }
        return count
    }
}
