import Foundation
import Testing
@testable import Salvo

/// The real store against the real `salvo` program and its demo cloud: the
/// same commands that the buttons of the app run.
///
/// Every process gets `--demo`, its own demo folder and its own home folder,
/// so nothing here can reach a real cloud account, the user's demo cloud or
/// the user's `~/.ssh/config`. The suite is skipped when the app was built
/// without the CLI.
@Suite("End to end on the demo cloud", .enabled(if: ProcessTransport.findExecutable() != nil), .serialized)
@MainActor
struct LiveDemoTests {
    /// A fresh, isolated demo world.
    final class World {
        let root: URL
        let transport: ProcessTransport
        let cli: SalvoCLI

        /// `openLogins`: tool IDs that report an open login in this world.
        init(openLogins: String? = nil) throws {
            root = FileManager.default.temporaryDirectory.appendingPathComponent("salvo-live-\(UUID().uuidString)")
            try FileManager.default.createDirectory(at: root.appendingPathComponent("home"), withIntermediateDirectories: true)
            var environment = [
                // The demo cloud keeps to its own folder. The home folder is
                // the test's own as well, as a second fence.
                "HOME": root.appendingPathComponent("home").path,
                "SALVO_DEMO_DIR": root.appendingPathComponent("demo").path,
                "SALVO_FAKE_DELAY": "15",
            ]
            if let openLogins { environment["SALVO_FAKE_LOGINS_OPEN"] = openLogins }
            transport = ProcessTransport(
                executable: ProcessTransport.findExecutable(),
                demo: true,
                extraEnvironment: environment
            )
            cli = SalvoCLI(transport: transport)
        }

        deinit {
            try? FileManager.default.removeItem(at: root)
        }

        /// Three machines and a month of history.
        func seed() async {
            let process = transport.launch(CLICommand(["demo-seed", "--reset"]))
            do { for try await _ in process.lines {} } catch {}
        }
    }

    @Test("Watch, start, stop with refusal, keep, settings, new, delete, costs, doctor")
    func daily() async throws {
        let world = try World()
        await world.seed()
        let store = Store(cli: world.cli)
        store.startWatching()
        try await StoreTests.wait("the first frame", timeout: .seconds(20)) { store.isLive }
        // From here the test looks when it wants to (the store does so after
        // each action). Two `salvo` processes at the same moment can trip
        // over the demo cloud's state file, see docs/notes/app.md.
        store.stopWatching()
        #expect(store.machines.map(\.name) == ["dev", "studio", "render"])
        #expect(store.machine("dev")?.state == .running)
        #expect(store.machine("render")?.state == .off)
        #expect((store.machine("dev")?.status?.history ?? []).count > 10)
        #expect(store.overall == .running)

        // Everything the window loads.
        await store.loadSettings()
        await store.loadCatalog()
        await store.loadAccounts()
        await store.loadCost(force: true)
        await store.loadSizes(provider: "demo", location: "demo1")
        #expect(store.catalogError == nil)
        #expect((store.catalog?.tools ?? []).count > 5)
        #expect(store.accounts?.first?.name == "demo")
        #expect((store.cost?.sessions ?? 0) > 10)
        #expect(store.sizes(provider: "demo", location: "demo1")?.sizes?.count == 5)

        // Start.
        store.start("render")
        #expect(store.state(of: try #require(store.machine("render"))) == .starting)
        try await StoreTests.wait("the start", timeout: .seconds(30)) { store.operation(of: "render")?.isRunning == false }
        let start = try #require(store.operation(of: "render"))
        #expect(start.failure == nil)
        #expect(start.steps.contains { $0.id == "server" && $0.state == .done })
        #expect(start.ticks.allSatisfy { $0 == .done })
        #expect(store.machine("render")?.state == .running, "The result of the start carries the running machine.")

        // Stop refuses while work runs, and Stop anyway goes through. The
        // demo's dev machine is busy at some times and idle at others.
        await store.refresh()
        let busy = store.machine("dev")?.status?.idle?.active == true
        store.stop("dev")
        if busy {
            try await StoreTests.wait("the refusal", timeout: .seconds(20)) { store.stopRefusals["dev"] != nil }
            #expect(store.stopRefusals["dev"]?.code == .busy)
            #expect(store.stopRefusals["dev"]?.message.contains("dev") == true)
            #expect(store.operation(of: "dev") == nil)
            #expect(store.machine("dev")?.state == .running)
            // A person presses Stop Anyway a moment later. Without the pause
            // this stop runs at the same moment as the store's look after
            // the refusal, and the demo cloud's state file does not take two
            // writers (see docs/notes/app.md).
            try await Task.sleep(for: .milliseconds(600))
            store.stop("dev", force: true)
        } else {
            // An idle machine shows when it will stop itself.
            #expect(store.stopRefusals["dev"] == nil)
        }
        try await StoreTests.wait("the stop", timeout: .seconds(30)) { store.operation(of: "dev")?.isRunning == false }
        #expect(store.operation(of: "dev")?.failure == nil)
        // The result of a stop has no machine in it; the store looks once.
        try await StoreTests.wait("the off state", timeout: .seconds(10)) { store.machine("dev")?.state == .off }
        #expect(store.machine("dev")?.lastSession?.reason == "salvo down")

        // Keep.
        await store.keep("studio", "2h")
        #expect(store.actionErrors["studio"] == nil)
        #expect(store.machine("studio")?.status?.idle?.keepUntil.ifSet != nil)
        await store.keep("studio", "off")
        #expect(store.machine("studio")?.status?.idle?.keepUntil.ifSet == nil)

        // Settings of a machine.
        let notes = try await store.change("render", ["idle": "45", "note": "for the tests", "size": "l"])
        #expect(!notes.isEmpty)
        #expect(store.machine("render")?.config?.idleMinutes == 45)
        #expect(store.machine("render")?.config?.note == "for the tests")
        #expect(store.machine("render")?.config?.size == "l")
        do {
            _ = try await store.change("render", ["warp_drive": "on"])
            Issue.record("A setting that does not exist was accepted.")
        } catch {
            #expect(!CLIError.from(error).message.isEmpty)
        }
        do {
            _ = try await store.change("render", ["size": "galactic"])
            Issue.record("A size that does not exist was accepted.")
        } catch {
            #expect(!CLIError.from(error).message.isEmpty)
            #expect(store.machine("render")?.config?.size == "l", "A refused change changes nothing.")
        }

        // A command that needs a running machine says so with a code.
        await store.keep("dev", "1h")
        #expect(store.actionErrors["dev"]?.code == .off)
        store.actionErrors["dev"] = nil

        // New machine, then delete it.
        var draft = MachineDraft.fresh(store: store, name: "scratch")
        draft.size = "s"
        draft.idleMinutes = 20
        draft.tools.insert("bun")
        try await store.create(draft)
        let scratch = try #require(store.machine("scratch"))
        #expect(scratch.state == .off)
        #expect(scratch.config?.idleMinutes == 20)
        #expect(scratch.config?.tools?.contains("bun") == true)
        do {
            try await store.create(draft)
            Issue.record("A second machine with the same name was accepted.")
        } catch {
            #expect(!CLIError.from(error).message.isEmpty)
        }
        try await store.delete("scratch")
        #expect(store.machine("scratch") == nil)

        // Costs, tax and doctor.
        let before = try #require(store.cost?.total)
        try await store.setTaxPercent(0)
        let without = try #require(store.cost?.total)
        try await store.setTaxPercent(19)
        #expect(without < before || before == without * 1.19 || abs(before - without * 1.19) < 0.05)
        #expect(store.settings?.taxPercent == 19)
        await store.runDoctor()
        #expect((store.doctor?.findings ?? []).count >= 3)
        await store.runDoctor(fix: true)
        #expect(store.doctorError == nil)
        #expect(store.doctor?.findings?.contains { $0.level == .fail } == false)
    }

    @Test("The setup: connect a cloud, choose a location, make the first machine, start it")
    func setup() async throws {
        let world = try World()
        let store = Store(cli: world.cli)
        let model = Onboarding(store: store)
        await model.begin()
        #expect(store.accounts?.isEmpty == true)
        #expect(store.catalogError == nil)
        #expect(model.step == .connect)

        // The demo cloud needs no key: one click connects it. Its location is
        // chosen without a question.
        let fake = try #require(model.connect.providers.first { $0.kind == "fake" })
        await model.choose(fake)
        #expect(model.connect.error == nil)
        #expect(model.step == .machine)
        #expect(!model.draft.location.isEmpty)
        #expect(store.accounts?.first?.location == model.draft.location)
        #expect(model.connect.values.isEmpty, "The token does not stay in memory.")
        #expect(model.draft.name == "dev")
        #expect(model.canStart)

        model.draft.name = "first"
        model.draft.size = "s"
        await model.start()
        #expect(model.error == nil)
        #expect(model.step == .start)
        #expect(!model.isReady)
        #expect(store.machine("first") != nil)
        #expect(store.catalog?.sshIncluded == true, "`ssh <machine>` was set up, in the test's own home folder.")

        try await StoreTests.wait("the first start", timeout: .seconds(60)) { model.progress?.isRunning == false }
        let progress = try #require(model.progress)
        #expect(progress.failure == nil)
        // The first start of an account builds the system image.
        #expect(progress.buildsImage)
        #expect(progress.steps.contains { $0.id == "image.recipe" && $0.state == .done })
        #expect(progress.steps.contains { $0.id == "tools" })
        #expect(model.isReady)
        let first = try #require(store.machine("first"))
        #expect(store.state(of: first) == .running)
    }

    @Test("Logins: the start reports them, the login run finishes them, the tools then say so")
    func logins() async throws {
        let world = try World(openLogins: "claude,codex")
        await world.seed()
        let store = Store(cli: world.cli)
        await store.refresh()
        await store.loadCatalog()
        await store.loadAccounts()
        // A new machine has a new volume, so nothing is signed in on it yet.
        try await store.create(MachineDraft.fresh(store: store, name: "render2"))
        #expect(store.machine("render2")?.state == .off)
        await logins(on: "render2", in: store, world: world)
    }

    private func logins(on name: String, in store: Store, world: World) async {
        do {
            try await runLogins(on: name, in: store, world: world)
        } catch {
            Issue.record("The login run threw: \(error)")
        }
    }

    private func runLogins(on name: String, in store: Store, world: World) async throws {
        store.start(name)
        try await StoreTests.wait("the start", timeout: .seconds(30)) { store.operation(of: name)?.isRunning == false }
        let open = try #require(store.operation(of: name)).needLogin
        #expect(Set(open) == ["claude", "codex"])
        #expect(Set((store.machine(name)?.openLogins ?? []).map(\.id)) == ["claude", "codex"], "The machine in the result of the start says which logins are open.")

        let session = LoginSession(machine: name)
        session.start(cli: world.cli) { await store.refreshStatus(name) }
        try await StoreTests.wait("the logins", timeout: .seconds(40)) { session.finished }
        #expect(session.error == nil)
        #expect(session.steps.map(\.tool) == open)
        #expect(session.steps.allSatisfy { $0.state == .done })
        for step in session.steps {
            #expect(!step.title.isEmpty)
            #expect(step.link != nil, "The login gave a link.")
            #expect(step.code != nil, "The app found the code in the output of \(step.tool).")
        }
        #expect(session.stillOpen.isEmpty)
        #expect(store.machine(name)?.openLogins.isEmpty == true, "The demo cloud remembers the logins.")
    }

    @Test("Open in editor before `ssh <machine>` is set up: the error has its code")
    func editorNeedsSSH() async throws {
        let world = try World()
        await world.seed()
        let store = Store(cli: world.cli)
        await store.refresh()
        await store.openInEditor("studio", editor: nil)
        // The app answers this code with a button that runs `salvo ssh-config --install`.
        #expect(store.actionErrors["studio"]?.code == .sshNotIncluded)
        // The demo cloud writes its SSH config into its own folder.
        let result = try await world.cli.sshConfig(install: true)
        #expect(result.included == true)
        #expect(result.path?.hasPrefix(world.root.path) == true || result.path?.contains(world.root.lastPathComponent) == true)
        #expect(!FileManager.default.fileExists(atPath: world.root.appendingPathComponent("home/.ssh/config").path), "Nothing was written to ~/.ssh in demo mode.")
    }

    @Test("A credential that the cloud refuses shows the CLI's words")
    func badKind() async throws {
        let world = try World()
        do {
            _ = try await world.cli.addProvider(kind: "nimbus", fields: [(key: "token", value: "x", secret: true)])
            Issue.record("An unknown cloud was accepted.")
        } catch {
            let failure = CLIError.from(error)
            #expect(!failure.message.isEmpty)
            #expect(failure.exitCode != 0)
        }
    }
}
