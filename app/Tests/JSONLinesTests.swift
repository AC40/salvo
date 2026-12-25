import Foundation
import Testing
@testable import Salvo

@Suite("The JSON lines parser")
struct JSONLinesTests {
    @Test("A line that arrives in pieces comes out whole")
    func partialLines() {
        var buffer = LineBuffer()
        #expect(buffer.append(Data(#"{"event":{"kind":"step_"#.utf8)).isEmpty)
        #expect(buffer.append(Data(#"start","step":"look"}}"#.utf8)).isEmpty)
        let lines = buffer.append(Data("\n{\"res".utf8))
        #expect(lines.count == 1)
        #expect(String(decoding: lines[0], as: UTF8.self) == #"{"event":{"kind":"step_start","step":"look"}}"#)
        #expect(buffer.append(Data("ult\":1}\n".utf8)).map { String(decoding: $0, as: UTF8.self) } == [#"{"result":1}"#])
        #expect(buffer.flush() == nil)
    }

    @Test("Several lines in one read, empty lines, and Windows line ends")
    func manyLines() {
        var buffer = LineBuffer()
        let lines = buffer.append(Data("a\r\n\nb\n\r\nc".utf8)).map { String(decoding: $0, as: UTF8.self) }
        #expect(lines == ["a", "b"])
        #expect(buffer.flush().map { String(decoding: $0, as: UTF8.self) } == "c")
        #expect(buffer.flush() == nil)
    }

    @Test("Every split point of a real recording gives the same lines")
    func everySplit() throws {
        let data = try Fixture.data("down.ndjson") + Data(#"{"event":{"kind":"note","detail":"ü €"}}"#.utf8) + Data("\n".utf8)
        var whole = LineBuffer()
        let expected = whole.append(data)
        #expect(expected.count == (try Fixture.lines("down.ndjson")).count + 1)
        for split in 0...data.count {
            var buffer = LineBuffer()
            var lines = buffer.append(data.prefix(split))
            lines += buffer.append(data.dropFirst(split))
            #expect(lines == expected)
        }
    }

    @Test("Events and the result of one command come in order")
    func mixedLines() throws {
        let text = """
        {"event":{"time":"2026-12-16T01:34:57.257435+01:00","machine":"studio","kind":"step_start","step":"look","title":"Looking at Demo cloud"}}
        this line is not JSON
        {"event":{"machine":"studio","kind":"step_done","step":"look","title":"Looked at Demo cloud","detail":"studio is off","seconds":0.0003}}
        {"future":{"anything":true}}
        {"login":{"tool":"claude","kind":"link","url":"https://example.com/"}}
        {"result":{"machine":"studio","was_off":false,"seconds":1.5}}
        """
        var kinds: [String] = []
        var buffer = LineBuffer()
        for line in buffer.append(Data((text + "\n").utf8)) {
            switch try CLILineDecoder.decode(line, as: DownResult.self) {
            case .event(let event): kinds.append("event:\(event.kind.rawValue)")
            case .login(let login): kinds.append("login:\(login.kind.rawValue)")
            case .result(let result): kinds.append("result:\(result.machine ?? "")")
            case .frame: kinds.append("frame")
            case .other: kinds.append("other")
            }
        }
        #expect(kinds == ["event:step_start", "other", "event:step_done", "other", "login:link", "result:studio"])
    }

    @Test("A result of the wrong shape is an error, not silence")
    func wrongResult() {
        let line = Data(#"{"result":{"machines":"none"}}"#.utf8)
        #expect(throws: (any Error).self) {
            _ = try CLILineDecoder.decode(line, as: MachineList.self)
        }
    }

    @Test("The error line is found after other text on standard error")
    func errorLine() {
        let stderr = Data("Warning: Permanently added the host key.\n{\"error\":{\"code\":\"busy\",\"message\":\"dev is working: Claude Code is working in ~/dev/storefront.\",\"hint\":\"Wait for it to finish, or stop anyway: salvo down dev --force\"}}\n".utf8)
        let error = CLIError.parse(standardError: stderr, exitCode: 1)
        #expect(error.message.hasPrefix("dev is working"))
        #expect(error.code == .busy)
        let plain = CLIError.parse(standardError: Data("panic: boom\n".utf8), exitCode: 2)
        #expect(plain.message == "panic: boom")
        #expect(plain.exitCode == 2)
        let silent = CLIError.parse(standardError: Data(), exitCode: 3)
        #expect(!silent.message.isEmpty)
        #expect(!silent.hint.isEmpty)
    }
}
