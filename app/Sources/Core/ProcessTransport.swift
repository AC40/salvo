import Foundation

/// Runs the real `salvo` program.
struct ProcessTransport: CLITransport {
    var executable: URL?
    /// Every command works on the demo cloud: the environment gets
    /// `SALVO_DEMO=1`, and the command gets `--demo` as well, because the CLI
    /// does not honor the variable alone yet (see docs/notes/app.md).
    var demo: Bool
    var extraEnvironment: [String: String] = [:]

    /// The CLI inside the app bundle, or the one that `SALVO_CLI` names.
    static func findExecutable(environment: [String: String] = ProcessInfo.processInfo.environment) -> URL? {
        let bundled = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/salvo")
        if FileManager.default.isExecutableFile(atPath: bundled.path) { return bundled }
        if let path = environment["SALVO_CLI"], FileManager.default.isExecutableFile(atPath: path) {
            return URL(fileURLWithPath: path)
        }
        return nil
    }

    var environment: [String: String] {
        var environment = ProcessInfo.processInfo.environment
        // An app that starts from the Finder has a short PATH. The CLI looks
        // for ssh, az, gcloud, tailscale and the editors there.
        let home = environment["HOME"] ?? NSHomeDirectory()
        let extra = ["/opt/homebrew/bin", "/usr/local/bin", "\(home)/.local/bin"]
        let current = (environment["PATH"] ?? "/usr/bin:/bin:/usr/sbin:/sbin").split(separator: ":").map(String.init)
        environment["PATH"] = (current + extra.filter { !current.contains($0) }).joined(separator: ":")
        if demo { environment["SALVO_DEMO"] = "1" } else { environment.removeValue(forKey: "SALVO_DEMO") }
        environment.merge(extraEnvironment) { _, new in new }
        return environment
    }

    /// A write to a program that ended must not end the app.
    private static let ignoreBrokenPipes: Void = { signal(SIGPIPE, SIG_IGN) }()

    func launch(_ command: CLICommand) -> CLIProcess {
        _ = Self.ignoreBrokenPipes
        let (stream, continuation) = AsyncThrowingStream<Data, Error>.makeStream(bufferingPolicy: .unbounded)
        guard let executable else {
            continuation.finish(throwing: CLIError(
                message: "The salvo program is missing from the app.",
                hint: "Install Salvo again."
            ))
            return CLIProcess(lines: stream, send: { _ in }, cancel: {})
        }

        let process = Process()
        process.executableURL = executable
        process.arguments = (demo ? ["--demo"] : []) + command.arguments
        process.environment = environment
        let output = Pipe()
        let errors = Pipe()
        let input = Pipe()
        process.standardOutput = output
        process.standardError = errors
        process.standardInput = input

        let run = Run(process: process, input: input.fileHandleForWriting, continuation: continuation)

        output.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if data.isEmpty {
                handle.readabilityHandler = nil
                run.outputEnded()
            } else {
                run.output(data)
            }
        }
        errors.fileHandleForReading.readabilityHandler = { handle in
            let data = handle.availableData
            if data.isEmpty {
                handle.readabilityHandler = nil
                run.errorsEnded()
            } else {
                run.errors(data)
            }
        }
        process.terminationHandler = { process in
            run.exited(status: process.terminationStatus)
        }
        continuation.onTermination = { _ in run.stop() }

        do {
            try process.run()
        } catch {
            output.fileHandleForReading.readabilityHandler = nil
            errors.fileHandleForReading.readabilityHandler = nil
            continuation.finish(throwing: CLIError(
                message: "The salvo program did not start.",
                hint: error.localizedDescription
            ))
            return CLIProcess(lines: stream, send: { _ in }, cancel: {})
        }

        if let text = command.input {
            run.write(text)
        }
        if !command.keepsInputOpen {
            run.closeInput()
        }
        return CLIProcess(
            lines: stream,
            send: { line in run.write(line.hasSuffix("\n") ? line : line + "\n") },
            cancel: { run.stop() }
        )
    }

    /// The state of one running process. The pipes, the exit and the consumer
    /// all call in from different threads.
    private final class Run: @unchecked Sendable {
        private let lock = NSLock()
        private let process: Process
        private let input: FileHandle
        private let continuation: AsyncThrowingStream<Data, Error>.Continuation
        private var buffer = LineBuffer()
        private var errorData = Data()
        private var outputDone = false
        private var errorsDone = false
        private var status: Int32?
        private var finished = false
        private var inputClosed = false

        init(process: Process, input: FileHandle, continuation: AsyncThrowingStream<Data, Error>.Continuation) {
            self.process = process
            self.input = input
            self.continuation = continuation
        }

        func output(_ data: Data) {
            lock.lock()
            let lines = buffer.append(data)
            lock.unlock()
            for line in lines { continuation.yield(line) }
        }

        func errors(_ data: Data) {
            lock.lock()
            if errorData.count < 1_000_000 { errorData.append(data) }
            lock.unlock()
        }

        func outputEnded() {
            lock.lock()
            let rest = buffer.flush()
            outputDone = true
            lock.unlock()
            if let rest { continuation.yield(rest) }
            finishIfComplete()
        }

        func errorsEnded() {
            lock.lock()
            errorsDone = true
            lock.unlock()
            finishIfComplete()
        }

        func exited(status: Int32) {
            lock.lock()
            self.status = status
            lock.unlock()
            finishIfComplete()
            // A child of the CLI (ssh) can keep a pipe open after the CLI
            // ended. Do not wait for it for long.
            DispatchQueue.global().asyncAfter(deadline: .now() + 1) { [self] in
                finishIfComplete(force: true)
            }
        }

        private func finishIfComplete(force: Bool = false) {
            lock.lock()
            guard !finished, let status, force || (outputDone && errorsDone) else {
                lock.unlock()
                return
            }
            finished = true
            let rest = outputDone ? nil : buffer.flush()
            let errorData = errorData
            lock.unlock()
            if let rest { continuation.yield(rest) }
            closeInput()
            if status == 0 {
                continuation.finish()
            } else {
                continuation.finish(throwing: CLIError.parse(standardError: errorData, exitCode: status))
            }
        }

        func write(_ text: String) {
            lock.lock()
            let closed = inputClosed
            lock.unlock()
            guard !closed else { return }
            try? input.write(contentsOf: Data(text.utf8))
        }

        func closeInput() {
            lock.lock()
            let closed = inputClosed
            inputClosed = true
            lock.unlock()
            if !closed { try? input.close() }
        }

        func stop() {
            lock.lock()
            let alreadyFinished = finished
            lock.unlock()
            if !alreadyFinished, process.isRunning {
                process.terminate()
            }
        }
    }
}

/// A transport that answers from a script. Tests and previews use it.
final class ScriptedTransport: CLITransport, @unchecked Sendable {
    struct Reply: Sendable {
        /// Lines of standard output.
        var lines: [String]
        /// When set, the command fails with this error after its lines.
        var error: CLIError?
        /// The pause before each line.
        var delay: Duration = .zero
        /// Never ends by itself (for `watch`).
        var staysOpen = false
        /// The last line waits for `releaseLastLine()`, so that a test can look
        /// at a command that still runs, however busy the computer is.
        var holdsLastLine = false

        init(lines: [String] = [], error: CLIError? = nil, delay: Duration = .zero, staysOpen: Bool = false, holdsLastLine: Bool = false) {
            self.lines = lines
            self.error = error
            self.delay = delay
            self.staysOpen = staysOpen
            self.holdsLastLine = holdsLastLine
        }

        static func result(_ json: String) -> Reply { Reply(lines: ["{\"result\":\(json)}"]) }
        static func failure(_ message: String, hint: String = "") -> Reply {
            Reply(error: CLIError(message: message, hint: hint))
        }
        static func text(_ text: String) -> Reply {
            Reply(lines: text.split(separator: "\n").map(String.init))
        }
    }

    private let lock = NSLock()
    private var handlers: [@Sendable (CLICommand) -> Reply?] = []
    private var log: [CLICommand] = []
    private var typed: [String] = []
    private var lastLineReleased = false

    init() {}

    /// Lets the commands end that hold their last line.
    func releaseLastLine() {
        lock.withLock { lastLineReleased = true }
    }

    /// Answers a command whose arguments start with `prefix`. Later
    /// registrations win, so a test can replace an answer.
    func on(_ prefix: [String], reply: @escaping @Sendable (CLICommand) -> Reply) {
        lock.lock()
        handlers.insert({ command in command.arguments.starts(with: prefix) ? reply(command) : nil }, at: 0)
        lock.unlock()
    }

    func on(_ prefix: [String], _ reply: Reply) {
        on(prefix) { _ in reply }
    }

    /// Every command that was started, in order.
    var commands: [CLICommand] {
        lock.lock()
        defer { lock.unlock() }
        return log
    }

    /// Every line that was written to a command's standard input with `send`.
    var sentLines: [String] {
        lock.lock()
        defer { lock.unlock() }
        return typed
    }

    func launch(_ command: CLICommand) -> CLIProcess {
        lock.lock()
        log.append(command)
        var reply: Reply?
        for handler in handlers {
            if let found = handler(command) {
                reply = found
                break
            }
        }
        lock.unlock()

        let (stream, continuation) = AsyncThrowingStream<Data, Error>.makeStream(bufferingPolicy: .unbounded)
        guard let reply else {
            continuation.finish(throwing: CLIError(
                message: "No answer is scripted for: salvo \(command.arguments.joined(separator: " "))",
                hint: ""
            ))
            return CLIProcess(lines: stream, send: { _ in }, cancel: {})
        }
        let task = Task {
            for (index, line) in reply.lines.enumerated() {
                if reply.delay > .zero { try? await Task.sleep(for: reply.delay) }
                if reply.holdsLastLine, index == reply.lines.count - 1 {
                    while !Task.isCancelled, !self.lock.withLock({ self.lastLineReleased }) {
                        try? await Task.sleep(for: .milliseconds(2))
                    }
                }
                if Task.isCancelled { break }
                continuation.yield(Data(line.utf8))
            }
            if Task.isCancelled {
                continuation.finish(throwing: CancellationError())
            } else if let error = reply.error {
                continuation.finish(throwing: error)
            } else if !reply.staysOpen {
                continuation.finish()
            }
        }
        continuation.onTermination = { _ in task.cancel() }
        return CLIProcess(
            lines: stream,
            send: { [weak self] line in
                guard let self else { return }
                self.lock.lock()
                self.typed.append(line)
                self.lock.unlock()
            },
            cancel: {
                task.cancel()
                continuation.finish(throwing: CancellationError())
            }
        )
    }
}
