import Foundation

/// Cuts a stream of bytes into lines. A read from a pipe can end in the middle
/// of a line, so the rest stays in the buffer until its end arrives.
struct LineBuffer: Sendable {
    private var pending = Data()

    /// Adds bytes and returns the lines that are now complete, without their
    /// line ends. Empty lines are left out.
    mutating func append(_ data: Data) -> [Data] {
        pending.append(data)
        var lines: [Data] = []
        while let newline = pending.firstIndex(of: 0x0A) {
            var line = pending[pending.startIndex..<newline]
            if line.last == 0x0D { line = line.dropLast() }
            if !line.isEmpty { lines.append(Data(line)) }
            pending = Data(pending[pending.index(after: newline)...])
        }
        return lines
    }

    /// The rest, when the stream ended without a last line end.
    mutating func flush() -> Data? {
        defer { pending = Data() }
        var line = pending[...]
        if line.last == 0x0D { line = line.dropLast() }
        return line.isEmpty ? nil : Data(line)
    }
}

/// One line of the CLI's standard output, see "Rules" in docs/CLI-JSON.md.
enum CLILine<Result: Decodable & Sendable>: Sendable {
    case event(StepEvent)
    case login(LoginEvent)
    case result(Result)
    case frame(WatchFrame)
    /// A line that this version does not know. The app skips it.
    case other
}

enum CLILineDecoder {
    private struct Probe: Decodable {
        var event: Skip?
        var login: Skip?
        var result: Skip?
        var machines: Skip?
        struct Skip: Decodable { init(from decoder: Decoder) throws {} }
        enum CodingKeys: String, CodingKey { case event, login, result, machines }
        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            event = c.contains(.event) ? try? c.decode(Skip.self, forKey: .event) : nil
            login = c.contains(.login) ? try? c.decode(Skip.self, forKey: .login) : nil
            result = c.contains(.result) ? try? c.decode(Skip.self, forKey: .result) : nil
            machines = c.contains(.machines) ? try? c.decode(Skip.self, forKey: .machines) : nil
        }
    }
    private static let resultStart = Data(#"{"result":"#.utf8)
    private static let frameStart = Data(#"{"alerts":"#.utf8)
    private struct EventLine: Decodable { var event: StepEvent }
    private struct LoginLine: Decodable { var login: LoginEvent }
    private struct ResultLine<R: Decodable>: Decodable { var result: R }

    /// Decodes one line. A line that is not JSON, or has a shape that this
    /// version does not know, is `.other`. A `result` line that does not fit
    /// the expected type throws, because then the answer is lost.
    static func decode<R: Decodable & Sendable>(_ line: Data, as type: R.Type = R.self) throws -> CLILine<R> {
        let decoder = SalvoJSON.decoder()
        // The CLI writes the kind of a line at its start. So most lines are
        // read once, and only a line that looks different is probed first.
        if line.starts(with: resultStart) {
            return .result(try decoder.decode(ResultLine<R>.self, from: line).result)
        }
        if line.starts(with: frameStart), let frame = try? decoder.decode(WatchFrame.self, from: line) {
            return .frame(frame)
        }
        guard let probe = try? decoder.decode(Probe.self, from: line) else { return .other }
        if probe.event != nil {
            guard let line = try? decoder.decode(EventLine.self, from: line) else { return .other }
            return .event(line.event)
        }
        if probe.login != nil {
            guard let line = try? decoder.decode(LoginLine.self, from: line) else { return .other }
            return .login(line.login)
        }
        if probe.result != nil {
            return .result(try decoder.decode(ResultLine<R>.self, from: line).result)
        }
        if probe.machines != nil {
            guard let frame = try? decoder.decode(WatchFrame.self, from: line) else { return .other }
            return .frame(frame)
        }
        return .other
    }
}

/// What the CLI says when a command fails. `message` says what happened and
/// `hint` says what to do. The app shows both as they are.
struct CLIError: Error, Equatable, Sendable, LocalizedError {
    var message: String
    var hint: String
    var exitCode: Int32
    /// What kind of failure this is, when the app can answer it with a
    /// button. "" for every other failure.
    var code: Code

    /// The `code` field of the error line. A code that this version does
    /// not know is kept, and the app treats it like "".
    struct Code: RawRepresentable, Hashable, Sendable {
        let rawValue: String
        init(rawValue: String) { self.rawValue = rawValue }

        static let none = Code(rawValue: "")
        /// `salvo down` refused because work runs. Offer "Stop Anyway".
        static let busy = Code(rawValue: "busy")
        /// The command needs a running machine.
        static let off = Code(rawValue: "off")
        /// `salvo code` needs `salvo ssh-config --install` first.
        static let sshNotIncluded = Code(rawValue: "ssh_not_included")
        /// The cloud has no server of this size right now.
        static let soldOut = Code(rawValue: "sold_out")
    }

    init(message: String, hint: String = "", exitCode: Int32 = 1, code: Code = .none) {
        self.message = message
        self.hint = hint
        self.exitCode = exitCode
        self.code = code
    }

    var errorDescription: String? { message }
    var recoverySuggestion: String? { hint.isEmpty ? nil : hint }

    /// Reads the error line from standard error. Other text there (a warning
    /// from ssh, for example) can come before it.
    static func parse(standardError: Data, exitCode: Int32) -> CLIError {
        let decoder = SalvoJSON.decoder()
        var buffer = LineBuffer()
        var lines = buffer.append(standardError)
        if let rest = buffer.flush() { lines.append(rest) }
        for line in lines.reversed() {
            if let parsed = try? decoder.decode(ErrorLine.self, from: line), let message = parsed.error.message?.nonEmpty {
                return CLIError(
                    message: message,
                    hint: parsed.error.hint ?? "",
                    exitCode: exitCode,
                    code: Code(rawValue: parsed.error.code ?? "")
                )
            }
        }
        let text = String(decoding: standardError, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        if let last = text.split(separator: "\n").last {
            return CLIError(message: String(last), hint: "", exitCode: exitCode)
        }
        return CLIError(
            message: "The salvo program stopped without an answer.",
            hint: "Try again. If it happens again, open Health in the Salvo window.",
            exitCode: exitCode
        )
    }

    static func from(_ error: Error) -> CLIError {
        if let error = error as? CLIError { return error }
        if error is CancellationError { return CLIError(message: "Cancelled.", hint: "", exitCode: 130) }
        return CLIError(message: error.localizedDescription, hint: "", exitCode: 1)
    }

    var isCancellation: Bool { exitCode == 130 && message == "Cancelled." }
}
