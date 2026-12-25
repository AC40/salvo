import AppKit
import Observation
import SwiftUI

/// The menu bar item and its panel.
///
/// The item is an `NSStatusItem` and the panel is a borderless `NSPanel`, not
/// a `MenuBarExtra`: the panel's view stays alive between clicks, so it shows
/// the last known state in the same frame in which it opens, and other parts
/// of the app (a notification, a `salvo://` link) can open and close it.
@MainActor
final class StatusItemController: NSObject {
    private let app: AppModel
    private let item: NSStatusItem
    private var panel: MenuPanel?
    private var timer: Timer?
    private var phase: Double = 0
    private var shown: (GlyphFill, CGFloat)?
    private var clickMonitor: Any?
    private var localMonitor: Any?

    init(app: AppModel) {
        self.app = app
        item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        super.init()
        item.behavior = []
        if let button = item.button {
            button.target = self
            button.action = #selector(toggle)
            button.sendAction(on: [.leftMouseDown, .rightMouseUp])
            button.setAccessibilityLabel("Salvo")
        }
        observe()
        // Make the panel now, so that the first click shows it at once.
        DispatchQueue.main.async { [weak self] in
            guard let self, self.panel == nil else { return }
            self.panel = self.makePanel()
        }
    }

    // MARK: Glyph

    /// Draws the glyph again whenever the overall state changes.
    private func observe() {
        withObservationTracking {
            render()
        } onChange: { [weak self] in
            Task { @MainActor in self?.observe() }
        }
    }

    private func render() {
        let store = app.store
        let overall = store.overall
        let running = store.runningCount
        let changing = store.machines.compactMap { store.activity(of: $0) }.filter(\.isRunning)

        var tooltip: String
        switch overall {
        case .idle:
            tooltip = store.machines.isEmpty ? "Salvo" : "Salvo: nothing runs"
            setGlyph(.absent)
            stopAnimation()
        case .running:
            tooltip = "Salvo: \(running) \(running == 1 ? "machine runs" : "machines run")"
            setGlyph(.present)
            stopAnimation()
        case .attention:
            tooltip = "Salvo: something needs you"
            setGlyph(.alert)
            stopAnimation()
        case .changing:
            let titles = changing.map(\.title)
            tooltip = "Salvo: \(titles.first ?? "working")"
            startAnimation()
        }
        item.button?.toolTip = tooltip
        item.button?.setAccessibilityValue(tooltip)
    }

    /// The share of the work that is done, over every machine that changes.
    private var changeLevel: Double {
        let store = app.store
        let activities = store.machines.compactMap { machine -> Double? in
            guard let activity = store.activity(of: machine), activity.isRunning, !activity.ticks.isEmpty else { return nil }
            let done = Double(activity.ticks.filter { $0 == .done }.count) + 0.5
            let share = done / Double(activity.ticks.count)
            return activity.kind == .up ? share : 1 - share
        }
        guard !activities.isEmpty else { return 0.5 }
        return activities.reduce(0, +) / Double(activities.count)
    }

    private func setGlyph(_ fill: GlyphFill, opacity: CGFloat = 1) {
        if let shown, shown.0 == fill, abs(shown.1 - opacity) < 0.02 { return }
        shown = (fill, opacity)
        item.button?.image = MenuBarGlyph.image(fill, opacity: opacity)
    }

    /// While a machine starts or stops, the fill of the block breathes: a
    /// gentle motion that says "working" without asking for attention.
    private func startAnimation() {
        let level = changeLevel
        if NSWorkspace.shared.accessibilityDisplayShouldReduceMotion {
            timer?.invalidate()
            timer = nil
            setGlyph(.partial(level))
            return
        }
        setGlyph(.partial(level), opacity: opacity(at: phase))
        guard timer == nil else { return }
        let timer = Timer(timeInterval: 1.0 / 15, repeats: true) { [weak self] _ in
            Task { @MainActor in
                guard let self else { return }
                self.phase += 1.0 / 15
                self.setGlyph(.partial(self.changeLevel), opacity: self.opacity(at: self.phase))
            }
        }
        RunLoop.main.add(timer, forMode: .common)
        self.timer = timer
    }

    private func opacity(at phase: Double) -> CGFloat {
        // One breath takes two seconds.
        CGFloat(0.62 + 0.38 * (0.5 + 0.5 * cos(phase * .pi)))
    }

    private func stopAnimation() {
        timer?.invalidate()
        timer = nil
        phase = 0
    }

    // MARK: Health

    /// What can be known in code about the item in the menu bar.
    struct Health: Equatable, CustomStringConvertible {
        var hasButton = false
        var hasTemplateImage = false
        var buttonSize = CGSize.zero
        /// The button in screen coordinates.
        var frame = CGRect.zero
        /// The button is on one of the screens. When the menu bar is full
        /// (a display with a notch), macOS keeps the item far off screen.
        var isOnScreen = false
        /// The window server draws the item's window right now.
        var isVisible = false

        /// The parts that the app itself is responsible for.
        var isWellFormed: Bool {
            hasButton && hasTemplateImage && buttonSize.width > 0 && buttonSize.height > 0
        }

        var description: String {
            "button \(hasButton ? "yes" : "no"), template image \(hasTemplateImage ? "yes" : "no"), "
                + "size \(Int(buttonSize.width))x\(Int(buttonSize.height)), "
                + "screen position x \(Int(frame.minX)) y \(Int(frame.minY)), "
                + "on screen \(isOnScreen ? "yes" : "no"), visible \(isVisible ? "yes" : "no")"
        }
    }

    func health() -> Health {
        var health = Health()
        guard let button = item.button else { return health }
        health.hasButton = true
        health.hasTemplateImage = button.image?.isTemplate == true
        health.buttonSize = button.bounds.size
        if let window = button.window {
            health.frame = window.convertToScreen(button.convert(button.bounds, to: nil))
            health.isOnScreen = window.screen != nil && NSScreen.screens.contains { $0.frame.intersects(health.frame) }
            health.isVisible = window.occlusionState.contains(.visible)
        }
        return health
    }

    /// Takes the item out of the menu bar. For tests.
    func remove() {
        closePanel()
        stopAnimation()
        NSStatusBar.system.removeStatusItem(item)
    }

    // MARK: Panel

    var isPanelOpen: Bool { panel?.isVisible == true }
    var panelFrame: NSRect? { panel?.frame }
    var panelWindow: NSWindow? { panel }

    @objc private func toggle() {
        if isPanelOpen {
            closePanel()
        } else {
            openPanel()
        }
    }

    /// Does what a click on the item does: the button performs its action.
    func pressItem() {
        item.button?.performClick(nil)
    }

    func openPanel() {
        guard let button = item.button, let buttonWindow = button.window, !isPanelOpen else { return }
        let panel = self.panel ?? makePanel()
        self.panel = panel
        app.panelSelection = nil
        app.store.setAttention("panel", true)
        Task { await app.store.loadCost() }
        if app.store.accounts == nil { Task { await app.store.loadAccounts() } }
        // Today's prices for the size menus. The store keeps them.
        Task {
            for machine in app.store.machines {
                await app.store.loadSizes(provider: machine.config?.provider, location: machine.config?.location, arch: machine.config?.arch)
            }
        }

        var anchor = buttonWindow.convertToScreen(button.convert(button.bounds, to: nil))
        if buttonWindow.screen == nil || !NSScreen.screens.contains(where: { $0.frame.intersects(anchor) }) {
            // The menu bar has no room for the item (a full menu bar on a
            // display with a notch), so macOS keeps it off screen. A link or
            // a notification can still open the panel: at the top right.
            let screen = NSScreen.main ?? NSScreen.screens.first
            let visible = screen?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
            anchor = NSRect(x: visible.maxX - 44, y: visible.maxY, width: 22, height: 22)
        }
        panel.anchor = anchor
        panel.place()
        button.highlight(true)
        NSApp.activate()
        panel.makeKeyAndOrderFront(nil)

        clickMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] _ in
            Task { @MainActor in self?.handleOutsideClick() }
        }
        localMonitor = NSEvent.addLocalMonitorForEvents(matching: [.keyDown]) { [weak self] event in
            guard let self else { return event }
            return self.handleKey(event) ? nil : event
        }
    }

    /// A click anywhere outside the app closes the panel.
    func handleOutsideClick() {
        closePanel()
    }

    /// The keys of the panel: Escape closes it, the arrows move through the
    /// machines, Return presses the primary button of the chosen one.
    /// Returns true when the key is used up.
    func handleKey(_ event: NSEvent) -> Bool {
        guard let panel, panel.isVisible, panel.isKeyWindow || event.window === panel else { return false }
        // A menu of the panel is open: the keys belong to the menu.
        if event.window !== panel, event.window != nil { return false }
        switch event.keyCode {
        case 53: // Escape
            closePanel()
            return true
        case 125: // Down
            app.movePanelSelection(by: 1)
            return true
        case 126: // Up
            app.movePanelSelection(by: -1)
            return true
        case 36, 76: // Return, Enter
            return app.activatePanelSelection()
        case 48: // Tab: the user moves through the controls instead.
            app.panelSelection = nil
            return false
        default:
            return false
        }
    }

    func closePanel() {
        guard let panel, panel.isVisible else { return }
        HoverCard.shared.close()
        panel.orderOut(nil)
        item.button?.highlight(false)
        app.panelSelection = nil
        app.store.setAttention("panel", false)
        if let clickMonitor { NSEvent.removeMonitor(clickMonitor) }
        if let localMonitor { NSEvent.removeMonitor(localMonitor) }
        clickMonitor = nil
        localMonitor = nil
    }

    private func makePanel() -> MenuPanel {
        let panel = MenuPanel(root: PanelRoot().environment(app))
        panel.onResignKey = { [weak self] in
            // A click on a Salvo window, or another app coming forward.
            self?.closePanel()
        }
        return panel
    }
}

/// The panel's content with its ground. It reports its height, and the panel
/// follows.
private struct PanelRoot: View {
    var body: some View {
        PanelView()
            .panelGround(cornerRadius: Metrics.panelCorner)
            .clipShape(RoundedRectangle(cornerRadius: Metrics.panelCorner, style: .continuous))
            .padding(MenuPanel.margin)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxHeight: .infinity, alignment: .top)
    }
}

final class MenuPanel: NSPanel {
    /// Room around the content for the shadow of the glass.
    static let margin: CGFloat = 14

    var anchor: CGRect = .zero
    var onResignKey: (() -> Void)?
    private var hosting: PanelHostingView?

    init<Root: View>(root: Root) {
        super.init(
            contentRect: NSRect(x: 0, y: 0, width: Metrics.panelWidth + 2 * Self.margin, height: 300),
            styleMask: [.borderless, .nonactivatingPanel, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        isFloatingPanel = true
        level = .popUpMenu
        backgroundColor = .clear
        isOpaque = false
        hasShadow = true
        hidesOnDeactivate = false
        // The panel does not make Salvo the active app. Without this, no
        // button in it shows its tooltip.
        allowsToolTipsWhenApplicationIsInactive = true
        isMovable = false
        isReleasedWhenClosed = false
        collectionBehavior = [.transient, .ignoresCycle, .fullScreenAuxiliary, .moveToActiveSpace]
        animationBehavior = .utilityWindow

        let hosting = PanelHostingView(rootView: AnyView(root))
        hosting.sizingOptions = [.intrinsicContentSize]
        hosting.onSizeChange = { [weak self] in
            // The content grew or shrank: a row began to show progress.
            DispatchQueue.main.async { self?.place() }
        }
        contentView = hosting
        self.hosting = hosting
    }

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }

    override func resignKey() {
        super.resignKey()
        // A menu that opens from the panel takes the key state for a moment.
        DispatchQueue.main.async { [weak self] in
            guard let self, self.isVisible, !self.isKeyWindow else { return }
            if NSApp.keyWindow == nil, NSApp.isActive, NSApp.currentEvent?.type != .leftMouseDown { return }
            if NSApp.keyWindow?.className.contains("Menu") == true { return }
            self.onResignKey?()
        }
    }

    /// Sizes the panel to its content and puts it under the menu bar item.
    func place() {
        guard let hosting, anchor != .zero else { return }
        let fitting = hosting.fittingSize
        let screen = NSScreen.screens.first { $0.frame.intersects(anchor) } ?? NSScreen.main
        let visible = screen?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let width = Metrics.panelWidth + 2 * Self.margin
        let height = min(fitting.height, visible.height - 8)
        var x = anchor.midX - width / 2
        x = min(max(x, visible.minX + 4 - Self.margin), visible.maxX - width - 4 + Self.margin)
        let y = anchor.minY - height + Self.margin - 5
        let frame = NSRect(x: x.rounded(), y: y.rounded(), width: width, height: height.rounded())
        if frame != self.frame {
            setFrame(frame, display: true)
            invalidateShadow()
        }
    }
}

/// Tells the panel when the height that the content wants has changed.
final class PanelHostingView: NSHostingView<AnyView> {
    var onSizeChange: (() -> Void)?

    required init(rootView: AnyView) {
        super.init(rootView: rootView)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("PanelHostingView is made in code.")
    }

    override func invalidateIntrinsicContentSize() {
        super.invalidateIntrinsicContentSize()
        onSizeChange?()
    }
}
