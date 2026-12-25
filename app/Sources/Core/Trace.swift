import Foundation

/// Times of the launch, for measurements: `SALVO_TRACE=1` prints a line such
/// as `SALVOTRACE live 412` on standard error. The number is milliseconds
/// since the process began. scripts/bench-app.sh reads it.
enum Trace {
    private static let isOn = ProcessInfo.processInfo.environment["SALVO_TRACE"] == "1"

    private static let began: TimeInterval = {
        var info = kinfo_proc()
        var size = MemoryLayout<kinfo_proc>.stride
        var name: [Int32] = [CTL_KERN, KERN_PROC, KERN_PROC_PID, getpid()]
        guard sysctl(&name, 4, &info, &size, nil, 0) == 0 else { return Date().timeIntervalSince1970 }
        let start = info.kp_proc.p_starttime
        return TimeInterval(start.tv_sec) + TimeInterval(start.tv_usec) / 1_000_000
    }()

    static func mark(_ what: String) {
        guard isOn else { return }
        let ms = Int((Date().timeIntervalSince1970 - began) * 1000)
        FileHandle.standardError.write(Data("SALVOTRACE \(what) \(ms)\n".utf8))
    }
}
