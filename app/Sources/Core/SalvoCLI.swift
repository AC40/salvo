import Foundation

/// One run of the `salvo` program.
struct CLICommand: Sendable, Equatable {
    var arguments: [String]
    /// Text for standard input. Secrets go here, never into `arguments`.
    var input: String?
    /// Leave standard input open after `input`, so that `send` can write more
    /// lines (for `salvo login`).
    var keepsInputOpen = false

    init(_ arguments: [String], input: String? = nil, keepsInputOpen: Bool = false) {
        self.arguments = arguments
        self.input = input
        self.keepsInputOpen = keepsInputOpen
    }
}

/// A running command. `lines` holds the lines of standard output. It ends
/// when the program ends, and it throws a `CLIError` when the exit status is
/// not 0. When the consumer stops reading, the program is stopped.
struct CLIProcess: Sendable {
    var lines: AsyncThrowingStream<Data, Error>
    var send: @Sendable (String) -> Void
    var cancel: @Sendable () -> Void
}

/// How commands are started. The app uses `ProcessTransport`; tests and
/// previews use `ScriptedTransport`.
protocol CLITransport: Sendable {
    func launch(_ command: CLICommand) -> CLIProcess
}

/// The app's only way to the cloud: it runs `salvo ... --json` and reads JSON.
struct SalvoCLI: Sendable {
    var transport: any CLITransport

    init(transport: any CLITransport) {
        self.transport = transport
    }

    // MARK: Running

    /// Runs a command and returns its `result`. Progress events go to `onEvent`.
    /// Cancelling the task stops the program.
    func run<R: Decodable & Sendable>(
        _ arguments: [String],
        input: String? = nil,
        as type: R.Type = R.self,
        onEvent: (@Sendable (StepEvent) -> Void)? = nil
    ) async throws -> R {
        let process = transport.launch(CLICommand(arguments + ["--json"], input: input))
        return try await withTaskCancellationHandler {
            var result: R?
            for try await line in process.lines {
                switch try CLILineDecoder.decode(line, as: R.self) {
                case .event(let event): onEvent?(event)
                case .result(let value): result = value
                case .login, .frame, .other: break
                }
            }
            try Task.checkCancellation()
            guard let result else {
                throw CLIError(
                    message: "The salvo program gave no answer.",
                    hint: "Try again. If it happens again, open Health in the Salvo window."
                )
            }
            return result
        } onCancel: {
            process.cancel()
        }
    }

    /// The stream of `salvo watch`. It ends when the program ends.
    func watch(interval: Duration) -> AsyncThrowingStream<WatchUpdate, Error> {
        let seconds = max(1, Int(interval.components.seconds))
        let process = transport.launch(CLICommand(["watch", "--interval", "\(seconds)s", "--json"]))
        return AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    for try await line in process.lines {
                        if case .frame(let frame) = try CLILineDecoder.decode(line, as: AnyResult.self) {
                            continuation.yield(WatchUpdate(frame: frame, raw: line))
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                task.cancel()
                process.cancel()
            }
        }
    }

    /// `salvo login <m>`: a stream of login steps and then the new tool
    /// states. Lines that the user types go to `send`.
    func login(machine: String, tool: String? = nil) -> LoginProcess {
        var arguments = ["login", machine]
        if let tool { arguments += ["--tool", tool] }
        let process = transport.launch(CLICommand(arguments + ["--json"], keepsInputOpen: true))
        let stream = AsyncThrowingStream<LoginLine, Error> { continuation in
            let task = Task {
                do {
                    for try await line in process.lines {
                        switch try CLILineDecoder.decode(line, as: ToolsResult.self) {
                        case .login(let event): continuation.yield(.step(event))
                        case .result(let result): continuation.yield(.finished(result))
                        case .event, .frame, .other: break
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in
                task.cancel()
                process.cancel()
            }
        }
        return LoginProcess(lines: stream, send: process.send, cancel: process.cancel)
    }

    // MARK: Commands

    func catalog() async throws -> Catalog { try await run(["catalog"]) }

    func machines(quick: Bool = false) async throws -> [MachineView] {
        let list: MachineList = try await run(["ls"] + (quick ? ["--quick"] : []))
        return list.machines ?? []
    }

    func status(_ machine: String) async throws -> MachineView { try await run(["status", machine]) }

    func up(_ machine: String, size: String? = nil, onEvent: @escaping @Sendable (StepEvent) -> Void) async throws -> UpResult {
        var arguments = ["up", machine, "--no-login"]
        if let size { arguments += ["--size", size] }
        return try await run(arguments, onEvent: onEvent)
    }

    func down(_ machine: String, force: Bool, onEvent: @escaping @Sendable (StepEvent) -> Void) async throws -> DownResult {
        try await run(["down", machine] + (force ? ["--force"] : []), onEvent: onEvent)
    }

    func keep(_ machine: String, _ duration: String) async throws -> KeepResult {
        try await run(["keep", machine, duration])
    }

    func new(_ draft: MachineDraft) async throws -> MachineChange { try await run(draft.arguments) }

    func set(_ machine: String, _ changes: [String: String]) async throws -> MachineChange {
        let pairs = changes.sorted { $0.key < $1.key }.map { "\($0.key)=\($0.value)" }
        return try await run(["set", machine] + pairs)
    }

    func watchService(_ machine: String, _ service: String, on: Bool) async throws -> ServicesResult {
        try await run(["services", on ? "add" : "rm", machine, service])
    }

    func availableServices(_ machine: String) async throws -> [WatchedService] {
        let list: AvailableServices = try await run(["services", "ls", machine])
        return list.available ?? []
    }

    /// Sends a test alert to this app and through the user's notify command.
    func testAlert() async throws { let _: AnyResult = try await run(["alerts", "test"]) }

    func remove(_ machine: String, onEvent: @escaping @Sendable (StepEvent) -> Void) async throws -> RemoveResult {
        try await run(["rm", machine, "--yes"], onEvent: onEvent)
    }

    func setDefault(_ machine: String) async throws -> DefaultResult { try await run(["default", machine]) }

    /// The hosts of the user's SSH config, for `salvo add`.
    func addHosts() async throws -> [AddHost] {
        let list: AddHostList = try await run(["add", "--list"])
        return list.hosts ?? []
    }

    /// Adds a server that the user has already. The events are the same
    /// kind as those of `salvo up`, and so is the result.
    func add(_ draft: AddServerDraft, onEvent: @escaping @Sendable (StepEvent) -> Void) async throws -> UpResult {
        try await run(draft.arguments, onEvent: onEvent)
    }

    func sizes(provider: String? = nil, location: String? = nil, arch: String? = nil) async throws -> SizesResult {
        var arguments = ["sizes"]
        if let provider = provider?.nonEmpty { arguments += ["--provider", provider] }
        if let location = location?.nonEmpty { arguments += ["--location", location] }
        if let arch = arch?.nonEmpty { arguments += ["--arch", arch] }
        return try await run(arguments)
    }

    func cost(days: Int = 30) async throws -> CostSummary { try await run(["cost", "--days", "\(days)"]) }

    func providers() async throws -> [ProviderAccount] {
        let list: ProviderList = try await run(["provider", "ls"])
        return list.providers ?? []
    }

    /// Connects a cloud account. Secret values travel on standard input, never
    /// as an argument: the argument says `key=-`. One such field takes all of
    /// standard input, so a key file with many lines goes as it is. Several
    /// take one line each, in the order of the flags.
    func addProvider(kind: String, fields: [(key: String, value: String, secret: Bool)], location: String? = nil) async throws -> ProviderAddResult {
        var arguments = ["provider", "add", kind]
        let filled = fields.filter { !$0.value.isEmpty }
        let secrets = filled.filter(\.secret)
        var input = ""
        for field in filled {
            if field.secret {
                arguments += ["--field", "\(field.key)=-"]
                if secrets.count == 1 {
                    input = field.value
                } else {
                    input += field.value.replacingOccurrences(of: "\r", with: "").replacingOccurrences(of: "\n", with: " ") + "\n"
                }
            } else {
                arguments += ["--field", "\(field.key)=\(field.value)"]
            }
        }
        if let location = location?.nonEmpty { arguments += ["--location", location] }
        return try await run(arguments, input: input.isEmpty ? nil : input)
    }

    func addDetectedProvider(kind: String) async throws -> ProviderAddResult {
        try await run(["provider", "add", kind, "--detect"])
    }

    func locations(account: String) async throws -> [CloudLocation] {
        let result: LocationsResult = try await run(["provider", "locations", account])
        return result.locations ?? []
    }

    func setLocation(account: String, location: String) async throws {
        let _: AnyResult = try await run(["provider", "location", account, location])
    }

    func removeProvider(_ account: String) async throws {
        let _: AnyResult = try await run(["provider", "rm", account])
    }

    func tools(_ machine: String, install: Bool = false) async throws -> ToolsResult {
        try await run(["tools", machine] + (install ? ["--install"] : []))
    }

    func doctor(fix: Bool = false) async throws -> DoctorResult { try await run(["doctor"] + (fix ? ["--fix"] : [])) }

    func config() async throws -> ConfigResult { try await run(["config"]) }

    func setConfig(_ key: String, _ value: String) async throws -> ConfigResult { try await run(["config", key, value]) }

    func sshConfig(install: Bool? = nil) async throws -> SSHConfigResult {
        // The SSH config names the program inside this app.
        if install == true, let problem = AppLocation.problem(Bundle.main.bundleURL) { throw problem }
        var arguments = ["ssh-config"]
        if let install { arguments.append(install ? "--install" : "--uninstall") }
        return try await run(arguments)
    }

    func skill(remove: Bool = false) async throws -> SkillResult { try await run(["skill"] + (remove ? ["--remove"] : [])) }

    func code(_ machine: String, editor: String?) async throws -> CodeResult {
        var arguments = ["code", machine]
        if let editor = editor?.nonEmpty { arguments += ["--editor", editor] }
        return try await run(arguments)
    }
}

/// One line of `salvo watch`, with its bytes for the cache on disk.
struct WatchUpdate: Sendable {
    var frame: WatchFrame
    var raw: Data
}

enum LoginLine: Sendable {
    case step(LoginEvent)
    case finished(ToolsResult)
}

struct LoginProcess: Sendable {
    var lines: AsyncThrowingStream<LoginLine, Error>
    var send: @Sendable (String) -> Void
    var cancel: @Sendable () -> Void
}

/// What the form for a server of the user's own collects, and the
/// `salvo add` arguments for it.
struct AddServerDraft: Equatable, Sendable {
    enum Tools: Equatable, Sendable {
        /// The CLI decides: the tools that are there, and the usual ones.
        case usual
        /// Watch the server and install nothing, not even the agent.
        case none
        case chosen(Set<String>)
    }

    /// A host of the SSH config, or user@address.
    var host = ""
    var name = ""
    var tools: Tools = .usual
    var note = ""

    var trimmedHost: String { host.trimmingCharacters(in: .whitespaces) }
    var machineName: String { name.trimmingCharacters(in: .whitespaces) }

    var arguments: [String] {
        // The app signs in itself, after the result.
        var arguments = ["add", trimmedHost, "--name", machineName, "--no-login"]
        switch tools {
        case .usual: break
        case .none: arguments.append("--watch-only")
        case .chosen(let ids):
            arguments += ids.isEmpty ? ["--no-tools"] : ["--tools", ids.sorted().joined(separator: ",")]
        }
        let note = note.trimmingCharacters(in: .whitespaces)
        if !note.isEmpty { arguments += ["--note", note] }
        return arguments
    }

    /// The machine name that `salvo add` would give a host. The same rule as
    /// the CLI's: the part after the @, up to the first dot, in small letters.
    static func suggestedName(for host: String) -> String {
        var text = host.trimmingCharacters(in: .whitespaces)
        if let at = text.firstIndex(of: "@") { text = String(text[text.index(after: at)...]) }
        if let dot = text.firstIndex(of: ".") { text = String(text[..<dot]) }
        var result = ""
        for character in text.lowercased() {
            if ("a"..."z").contains(character) || ("0"..."9").contains(character) {
                result.append(character)
            } else if character == "-" || character == "_" {
                result.append("-")
            }
        }
        result = String(result.trimmingCharacters(in: CharacterSet(charactersIn: "-")).prefix(24))
        if result.isEmpty || !("a"..."z").contains(result.first!) { result = "server-" + result }
        return result.trimmingCharacters(in: CharacterSet(charactersIn: "-"))
    }

    /// The reason why the host cannot be used, or nil.
    var hostProblem: String? {
        let host = trimmedHost
        if host.isEmpty { return nil }
        if host.contains(where: \.isWhitespace) || host.hasPrefix("-") {
            return "Give the name from your SSH config, or user@address."
        }
        return nil
    }

    func isReady(existing: [String]) -> Bool {
        !trimmedHost.isEmpty && hostProblem == nil
            && MachineDraft(name: machineName).isReady(existing: existing)
    }
}

/// What the new machine form collects, and the `salvo new` arguments for it.
struct MachineDraft: Equatable, Sendable {
    var name = ""
    var provider = ""
    var location = ""
    var size = "m"
    var idleMinutes = 30
    var alwaysOn = false
    var spot = false
    var volumeGb = 40
    var tools: Set<String> = []

    var arguments: [String] {
        var arguments = ["new", name.trimmingCharacters(in: .whitespaces), "--size", size]
        if !provider.isEmpty { arguments += ["--provider", provider] }
        if !location.isEmpty { arguments += ["--location", location] }
        if alwaysOn { arguments.append("--always-on") } else { arguments += ["--idle", "\(idleMinutes)"] }
        if spot { arguments.append("--spot") }
        if volumeGb != 40 { arguments += ["--volume", "\(volumeGb)"] }
        arguments += ["--tools", tools.sorted().joined(separator: ",")]
        return arguments
    }

    /// The reason why the name cannot be used, or nil.
    func nameProblem(existing: [String]) -> String? {
        let trimmed = name.trimmingCharacters(in: .whitespaces)
        if trimmed.isEmpty { return nil }
        if existing.contains(trimmed) { return "You already have a machine with this name." }
        let allowed = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyz0123456789-")
        if trimmed.unicodeScalars.contains(where: { !allowed.contains($0) }) || trimmed.hasSuffix("-") {
            return "Use small letters, digits and hyphens."
        }
        if let first = trimmed.first, !("a"..."z").contains(first) { return "Start with a letter." }
        if trimmed.count > 24 { return "Use 24 characters or fewer." }
        // The rule of `config.ValidNewName`: Salvo needs these for itself.
        if trimmed.hasPrefix("builder-") || trimmed.hasPrefix("image-") || trimmed.hasSuffix("-home") {
            return "Salvo uses names like this for its own servers. Take another one."
        }
        return nil
    }

    func isReady(existing: [String]) -> Bool {
        !name.trimmingCharacters(in: .whitespaces).isEmpty && nameProblem(existing: existing) == nil
    }
}
