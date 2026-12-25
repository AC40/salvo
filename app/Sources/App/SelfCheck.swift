import AppKit

/// A check of the menu bar item and the panel in the running app, without a
/// person: `Salvo --demo --self-check`.
///
/// It presses the item's button the way a click does, sends real key events
/// through the app's event queue, and reports each step on standard error as
/// `SELFCHECK pass` or `SELFCHECK FAIL`. The exit status is 0 when all pass.
///
/// What it cannot do: move the real pointer. So a click on the item in the
/// menu bar and a click on another app are not sent as mouse events; the
/// check calls the same code that those events call.
@MainActor
final class SelfCheck {
    private let app: AppModel
    private let statusItem: StatusItemController
    private var failures = 0

    init(app: AppModel, statusItem: StatusItemController) {
        self.app = app
        self.statusItem = statusItem
    }

    private func say(_ text: String) {
        FileHandle.standardError.write(Data("SELFCHECK \(text)\n".utf8))
    }

    private func check(_ what: String, _ passed: Bool) {
        if !passed { failures += 1 }
        say("\(passed ? "pass" : "FAIL") \(what)")
    }

    private func pause(_ seconds: Double = 0.35) async {
        try? await Task.sleep(for: .seconds(seconds))
    }

    /// Puts a key press into the app's event queue, addressed to the panel.
    private func press(key: UInt16) async {
        guard let window = statusItem.panelWindow else { return }
        let event = NSEvent.keyEvent(
            with: .keyDown,
            location: .zero,
            modifierFlags: [],
            timestamp: ProcessInfo.processInfo.systemUptime,
            windowNumber: window.windowNumber,
            context: nil,
            characters: "\u{F700}",
            charactersIgnoringModifiers: "\u{F700}",
            isARepeat: false,
            keyCode: key
        )
        if let event { NSApp.postEvent(event, atStart: false) }
        await pause()
    }

    func run() async {
        let health = statusItem.health()
        say("info status item: \(health)")
        check("the status item has a button, a template image and a size", health.isWellFormed)
        if !health.isOnScreen {
            say("info the item is not on a screen: the menu bar has no room for it")
        }

        statusItem.pressItem()
        await pause()
        check("a press on the item opens the panel", statusItem.isPanelOpen)
        check("the panel takes the keyboard", statusItem.panelWindow?.isKeyWindow == true)
        if let frame = statusItem.panelFrame, let screen = NSScreen.screens.first(where: { $0.frame.intersects(frame) }) {
            check("the panel is inside the screen", screen.frame.insetBy(dx: -20, dy: -20).contains(frame))
        } else {
            check("the panel is on a screen", false)
        }

        await press(key: 53)
        check("Escape closes the panel", !statusItem.isPanelOpen)

        statusItem.pressItem()
        await pause()
        statusItem.pressItem()
        await pause()
        check("a second press on the item closes the panel", !statusItem.isPanelOpen)

        statusItem.pressItem()
        await pause()
        statusItem.handleOutsideClick()
        await pause()
        check("the handler of a click outside closes the panel", !statusItem.isPanelOpen)

        // The arrow keys.
        var waited = 0.0
        while app.store.machines.isEmpty, waited < 8 {
            await pause(0.25)
            waited += 0.25
        }
        let names = app.store.machines.map(\.name)
        check("the list of machines arrived", !names.isEmpty)
        statusItem.pressItem()
        await pause()
        check("no row is chosen when the panel opens", app.panelSelection == nil)
        await press(key: 125)
        check("Down chooses the first machine", app.panelSelection == names.first)
        await press(key: 125)
        check("Down again chooses the next machine", app.panelSelection == (names.count > 1 ? names[1] : names.first))
        await press(key: 126)
        check("Up goes back", app.panelSelection == names.first)
        await press(key: 126)
        check("Up at the top stays at the top", app.panelSelection == names.first)

        // Return presses the primary button. Only on the demo cloud.
        if app.isDemo, let target = app.store.machines.first(where: { app.store.primaryAction(for: $0) == .start }) {
            app.panelSelection = target.name
            await press(key: 36)
            check("Return starts the chosen machine (\(target.name))", app.store.operation(of: target.name)?.kind == .up)
            check("the panel stays open while it starts", statusItem.isPanelOpen)
            var seconds = 0.0
            while app.store.operation(of: target.name)?.isRunning == true, seconds < 60 {
                await pause(0.25)
                seconds += 0.25
            }
            check("the start finished", app.store.operation(of: target.name)?.failure == nil && app.store.machine(target.name)?.state == .running)
            await press(key: 36)
            await pause(0.6)
            // Stop is in the row's menu. Return shows the machine instead.
            check("Return on a running machine shows it in the window", !statusItem.isPanelOpen && app.selection == .machine(target.name))
            check("Return does not stop a running machine", app.store.operation(of: target.name)?.kind != .down)
            app.store.stop(target.name, force: true)
            var stopping = 0.0
            while app.store.operation(of: target.name)?.isRunning == true, stopping < 60 {
                await pause(0.25)
                stopping += 0.25
            }
        } else {
            say("info Return was not sent: this is not the demo cloud, or no machine is off")
        }

        if !statusItem.isPanelOpen {
            statusItem.pressItem()
            await pause()
            await press(key: 125)
        }
        await press(key: 53)
        check("Escape closes the panel after the arrow keys", !statusItem.isPanelOpen)
        check("the chosen row is forgotten when the panel closes", app.panelSelection == nil)

        statusItem.pressItem()
        await pause()
        app.open()
        await pause(0.6)
        check("opening the window closes the panel", !statusItem.isPanelOpen)

        say(failures == 0 ? "done: all passed" : "done: \(failures) failed")
        app.store.stopWatching()
        exit(failures == 0 ? 0 : 1)
    }
}
