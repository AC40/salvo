import Foundation
@testable import Salvo

/// The recorded CLI output in app/Fixtures.
enum Fixture {
    static let folder: URL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Fixtures")

    static func data(_ name: String) throws -> Data {
        try Data(contentsOf: folder.appendingPathComponent(name))
    }

    static func text(_ name: String) throws -> String {
        String(decoding: try data(name), as: UTF8.self)
    }

    static func lines(_ name: String) throws -> [Data] {
        var buffer = LineBuffer()
        var lines = buffer.append(try data(name))
        if let rest = buffer.flush() { lines.append(rest) }
        return lines
    }

    /// The `result` of a fixture that holds one result line.
    static func result<R: Decodable & Sendable>(_ name: String, as type: R.Type = R.self) throws -> R {
        for line in try lines(name) {
            if case .result(let value) = try CLILineDecoder.decode(line, as: R.self) { return value }
        }
        throw CLIError(message: "\(name) holds no result line.")
    }

    static var all: [String] {
        ((try? FileManager.default.contentsOfDirectory(atPath: folder.path)) ?? []).sorted()
    }
}
