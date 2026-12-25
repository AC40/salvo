import Foundation
import Testing
@testable import Salvo

/// The real process runner, against small shell scripts. No `salvo` program
/// and no cloud is involved.
@Suite("Running a program")
struct ProcessTests {
    private func script(_ body: String) throws -> URL {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("salvo-fake-\(UUID().uuidString).sh")
        try ("#!/bin/sh\n" + body + "\n").write(to: url, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: url.path)
        return url
    }

    @Test("Events stream, the result decodes, and the demo flag reaches the program")
    func runs() async throws {
        let url = try script(#"""
        printf '{"event":{"kind":"step_start","step":"look","title":"Looking"}}\n'
        printf '{"event":{"kind":"step_done","step":"look",'
        sleep 0.05
        printf '"title":"Looked"}}\n{"result":{"machine":"%s","keep":"%s"}}' "$SALVO_DEMO" "$*"
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let cli = SalvoCLI(transport: ProcessTransport(executable: url, demo: true))
        let events = Counter()
        let result: KeepResult = try await cli.run(["keep", "studio", "2h"]) { _ in events.increment() }
        #expect(events.value == 2)
        #expect(result.machine == "1", "SALVO_DEMO=1 is set for the program.")
        #expect(result.keep == "--demo keep studio 2h --json", "The flag goes along, because the CLI ignores the variable alone.")
    }

    @Test("A failure becomes an error with message and hint")
    func fails() async throws {
        let url = try script(#"""
        echo 'some warning' >&2
        echo '{"error":{"message":"There is no machine named \"nope\".","hint":"Your machines: big, studio"}}' >&2
        exit 1
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let cli = SalvoCLI(transport: ProcessTransport(executable: url, demo: true))
        do {
            let _: KeepResult = try await cli.run(["keep", "nope", "2h"])
            Issue.record("No error was thrown.")
        } catch let error as CLIError {
            #expect(error.message == "There is no machine named \"nope\".")
            #expect(error.hint == "Your machines: big, studio")
            #expect(error.exitCode == 1)
        }
    }

    @Test("Standard input carries the secret")
    func input() async throws {
        let url = try script(#"""
        read secret
        printf '{"result":{"name":"%s","kind":"x"}}\n' "$secret"
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let cli = SalvoCLI(transport: ProcessTransport(executable: url, demo: true))
        let added = try await cli.addProvider(kind: "hetzner", fields: [(key: "token", value: "tok-123", secret: true)])
        #expect(added.name == "tok-123")
    }

    @Test("Cancelling the task ends the program")
    func cancels() async throws {
        let marker = FileManager.default.temporaryDirectory.appendingPathComponent("salvo-marker-\(UUID().uuidString)")
        let url = try script(#"""
        trap 'echo stopped > "\#(marker.path)"; exit 143' TERM
        printf '{"event":{"kind":"step_start","step":"server","title":"Starting"}}\n'
        while true; do sleep 0.05; done
        """#)
        defer {
            try? FileManager.default.removeItem(at: url)
            try? FileManager.default.removeItem(at: marker)
        }
        let cli = SalvoCLI(transport: ProcessTransport(executable: url, demo: true))
        let started = Counter()
        let task = Task {
            let _: UpResult = try await cli.run(["up", "studio"]) { _ in started.increment() }
        }
        while started.value == 0 { try await Task.sleep(for: .milliseconds(10)) }
        task.cancel()
        _ = await task.result
        var waited = 0
        while !FileManager.default.fileExists(atPath: marker.path), waited < 300 {
            try await Task.sleep(for: .milliseconds(10))
            waited += 1
        }
        #expect(FileManager.default.fileExists(atPath: marker.path), "The program got the signal to stop.")
    }

    @Test("A login: steps come out, typed lines go in")
    func login() async throws {
        let url = try script(#"""
        printf '{"login":{"tool":"claude","kind":"start","title":"Sign in to Claude","help":"A browser tab opens."}}\n'
        printf '{"login":{"tool":"claude","kind":"link","url":"https://example.com/auth"}}\n'
        printf '{"login":{"tool":"claude","kind":"output","text":"Paste code here if prompted > "}}\n'
        read code
        printf '{"login":{"tool":"claude","kind":"output","text":"got %s\\r\\n"}}\n' "$code"
        printf '{"login":{"tool":"claude","kind":"done","detail":""}}\n'
        printf '{"result":{"machine":"dev","tools":[{"id":"claude","installed":true,"logged_in":true}]}}\n'
        """#)
        defer { try? FileManager.default.removeItem(at: url) }
        let cli = SalvoCLI(transport: ProcessTransport(executable: url, demo: true))
        let process = cli.login(machine: "dev")
        var kinds: [String] = []
        var texts: [String] = []
        var finished: ToolsResult?
        for try await line in process.lines {
            switch line {
            case .step(let event):
                kinds.append(event.kind.rawValue)
                if let text = event.text { texts.append(text) }
                if event.kind == .output, event.text?.contains("Paste code") == true {
                    process.send("ABCD-1234")
                }
            case .finished(let result): finished = result
            }
        }
        #expect(kinds == ["start", "link", "output", "output", "done"])
        #expect(texts.last == "got ABCD-1234\r\n")
        #expect(finished?.tools?.first?.loggedIn == true)
    }

    @Test("A missing program gives an error that a person can read")
    func missing() async {
        let cli = SalvoCLI(transport: ProcessTransport(executable: nil, demo: true))
        do {
            _ = try await cli.catalog()
            Issue.record("No error was thrown.")
        } catch {
            #expect(CLIError.from(error).message == "The salvo program is missing from the app.")
        }
    }
}
