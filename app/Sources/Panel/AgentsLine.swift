import AppKit
import SwiftUI

/// The coding agents at work on a machine, as one line of the panel: the
/// first one, and how many more. The pointer on the line shows all of them in
/// a card next to the panel, so that the panel keeps its height.
struct AgentsLine: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app
    @Environment(\.fixedNow) private var fixedNow
    @State private var anchor = AnchorBox()
    @State private var hovering = false

    var body: some View {
        let agents = machine.activeAgents
        if let first = agents.first {
            let more = agents.count - 1
            HStack(spacing: 6) {
                BrandMark(id: first.tool, size: 13)
                Text(app.toolTitle(first.tool))
                    .font(.system(size: 12, weight: .medium))
                    .layoutPriority(1)
                Text(Format.projectName(first.project))
                    .font(.system(size: 12))
                    .foregroundStyle(Color.inkSecondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                if more > 0 {
                    Text("+\(more)")
                        .font(.system(size: 10.5, weight: .medium))
                        .monospacedDigit()
                        .foregroundStyle(hovering ? Color.ink : Color.inkSecondary)
                        .padding(.horizontal, 6)
                        .padding(.vertical, 1.5)
                        .background(Color.primary.opacity(hovering ? 0.16 : 0.09), in: Capsule())
                        .layoutPriority(1)
                }
            }
            .contentShape(Rectangle())
            .background(AnchorReader(box: anchor))
            .onHover { inside in
                hovering = inside
                guard more > 0, fixedNow == nil else { return }
                if inside {
                    HoverCard.shared.pointerEntered(owner: machine.name, anchor: anchor) {
                        AnyView(AgentCard(machine: machine).environment(app))
                    }
                } else {
                    HoverCard.shared.pointerLeft(owner: machine.name)
                }
            }
            // For development and for pictures: `--show agents` opens the card
            // without a pointer.
            .onReceive(NotificationCenter.default.publisher(for: .showAgentsCard)) { note in
                guard more > 0, note.object as? String == machine.name else { return }
                HoverCard.shared.pointerEntered(owner: machine.name, anchor: anchor) {
                    AnyView(AgentCard(machine: machine).environment(app))
                }
            }
            .onDisappear { HoverCard.shared.close(owner: machine.name) }
            .animation(.easeOut(duration: 0.12), value: hovering)
            .help(more > 0 ? "" : (first.project ?? ""))
            .accessibilityElement(children: .combine)
            .accessibilityLabel(label(first, more: more))
        }
    }

    private func label(_ first: AgentSession, more: Int) -> String {
        let one = "\(app.toolTitle(first.tool)) works in \(first.project ?? "a project")"
        return more > 0 ? "\(one), and \(more) more \(more == 1 ? "agent works" : "agents work")" : one
    }
}

/// All agents of a machine: the ones at work first, then the ones that rest.
struct AgentCard: View {
    let machine: MachineView
    @Environment(AppModel.self) private var app

    static let width: CGFloat = 320
    /// As many rows show without a scroll.
    private static let rowsInView = 8

    var body: some View {
        // The card lives outside the panel's view tree: it reads the machine
        // from the store, so that it follows the watch.
        let current = app.store.machine(machine.name) ?? machine
        let all = current.status?.agents ?? []
        let agents = all.filter { $0.active == true } + all.filter { $0.active != true }
        let working = current.activeAgents.count
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text("Coding agents on \(current.name)")
                    .font(.system(size: 12, weight: .semibold))
                    .lineLimit(1)
                    .truncationMode(.middle)
                Spacer(minLength: 6)
                Text("\(working) at work")
                    .font(.system(size: 11.5))
                    .monospacedDigit()
                    .foregroundStyle(Color.inkSecondary)
            }
            // A long list scrolls. It fades out at the bottom edge, to say
            // that it goes on; a scroll bar would be a second edge.
            let long = agents.count > Self.rowsInView
            ScrollView {
                VStack(alignment: .leading, spacing: 9) {
                    ForEach(Array(agents.enumerated()), id: \.offset) { _, agent in
                        AgentCardRow(agent: agent)
                    }
                }
                .padding(.bottom, long ? 18 : 0)
            }
            .scrollIndicators(.never)
            .scrollBounceBehavior(.basedOnSize)
            .frame(maxHeight: 338)
            .fixedSize(horizontal: false, vertical: true)
            .mask {
                LinearGradient(
                    stops: [
                        .init(color: .black, location: 0),
                        .init(color: .black, location: long ? 0.88 : 1),
                        .init(color: long ? .clear : .black, location: 1),
                    ],
                    startPoint: .top,
                    endPoint: .bottom
                )
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 12)
        .frame(width: Self.width, alignment: .leading)
    }
}

private struct AgentCardRow: View {
    let agent: AgentSession
    @Environment(AppModel.self) private var app

    var body: some View {
        let active = agent.active == true
        HStack(alignment: .top, spacing: 8) {
            BrandMark(id: agent.tool, size: 14, quiet: !active)
                .padding(.top, 1)
            VStack(alignment: .leading, spacing: 1) {
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    Text(app.toolTitle(agent.tool))
                        .font(.system(size: 12, weight: .medium))
                        .layoutPriority(1)
                    Text(Format.projectName(agent.project))
                        .font(.system(size: 12))
                        .foregroundStyle(Color.inkSecondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                    Spacer(minLength: 6)
                    Ticking(every: 30) { now in
                        Text(active ? "working" : agent.lastActive.ifSet.map { Format.ago($0, from: now) } ?? "idle")
                            .font(.system(size: 11.5))
                            .monospacedDigit()
                            .foregroundStyle(active ? Color.textRunning : Color.inkSecondary)
                            .layoutPriority(1)
                    }
                }
                if let project = agent.project?.nonEmpty {
                    // The end of a path tells two worktrees apart.
                    Text(project)
                        .font(.system(size: 11, design: .monospaced))
                        .foregroundStyle(Color.inkSecondary)
                        .lineLimit(1)
                        .truncationMode(.head)
                }
            }
        }
        .accessibilityElement(children: .combine)
    }
}

// MARK: - The card next to the panel

extension Notification.Name {
    /// Shows the card of the machine whose name is the object.
    static let showAgentsCard = Notification.Name("app.salvo.showAgentsCard")
}

/// Keeps the AppKit view of a SwiftUI view, to know where it is on the screen.
@MainActor
final class AnchorBox {
    weak var view: NSView?
}

private struct AnchorReader: NSViewRepresentable {
    let box: AnchorBox

    func makeNSView(context: Context) -> NSView {
        let view = NSView()
        box.view = view
        return view
    }

    func updateNSView(_ view: NSView, context: Context) {
        box.view = view
    }
}

/// A card that floats next to the panel while the pointer rests on a line of
/// it. It never takes the keyboard, so the panel stays the key window and
/// does not close. The pointer can move into the card, to scroll a long list.
@MainActor
final class HoverCard {
    static let shared = HoverCard()

    /// Room around the card for the shadow of the glass.
    private static let margin: CGFloat = 14
    private static let corner: CGFloat = 14

    private var window: NSPanel?
    private var owner: String?
    private var opening: Task<Void, Never>?
    private var closing: Task<Void, Never>?

    func pointerEntered(owner: String, anchor: AnchorBox, content: @escaping () -> AnyView) {
        closing?.cancel()
        closing = nil
        if window != nil, self.owner == owner { return }
        opening?.cancel()
        // A card that is open moves to the next line at once.
        let wait: Duration = window == nil ? .milliseconds(280) : .milliseconds(60)
        opening = Task { [weak self] in
            try? await Task.sleep(for: wait)
            guard !Task.isCancelled else { return }
            self?.show(owner: owner, anchor: anchor, content: content())
        }
    }

    func pointerLeft(owner: String) {
        guard self.owner == owner || window == nil else { return }
        opening?.cancel()
        opening = nil
        scheduleClose()
    }

    /// Closes the card of `owner`, or any card when `owner` is nil.
    func close(owner: String? = nil) {
        if let owner, owner != self.owner { return }
        opening?.cancel()
        closing?.cancel()
        opening = nil
        closing = nil
        if let window {
            window.parent?.removeChildWindow(window)
            window.orderOut(nil)
        }
        window = nil
        self.owner = nil
    }

    /// Makes the card as tall as its content. The top edge stays.
    private func refit() {
        guard let window, let hosting = window.contentView as? CardHostingView else { return }
        let height = hosting.fittingSize.height
        guard height > 0, abs(height - window.frame.height) > 0.5 else { return }
        var frame = window.frame
        frame.origin.y = frame.maxY - height
        frame.size.height = height
        window.setFrame(frame, display: true)
        window.invalidateShadow()
    }

    private func scheduleClose() {
        closing?.cancel()
        closing = Task { [weak self] in
            try? await Task.sleep(for: .milliseconds(240))
            guard !Task.isCancelled else { return }
            self?.close()
        }
    }

    private func show(owner: String, anchor: AnchorBox, content: AnyView) {
        guard let view = anchor.view, let parent = view.window, parent.isVisible else { return }
        close()
        let line = parent.convertToScreen(view.convert(view.bounds, to: nil))

        // Glass looks flat and gray in a window that is not key, and the card
        // never is. This material is told to stay active, so the card has
        // the same depth as the panel.
        let shape = RoundedRectangle(cornerRadius: Self.corner, style: .continuous)
        let root = content
            .background(VisualEffect(material: .popover, blending: .behindWindow))
            .overlay(shape.strokeBorder(Color.primary.opacity(0.14), lineWidth: 0.5))
            .clipShape(shape)
            .padding(Self.margin)
        let hosting = CardHostingView(rootView: AnyView(root))
        hosting.onPointer = { [weak self] inside in
            guard let self else { return }
            if inside {
                self.closing?.cancel()
                self.closing = nil
            } else {
                self.scheduleClose()
            }
        }
        hosting.onSizeChange = { [weak self] in
            // An agent came or went: the card follows its list.
            DispatchQueue.main.async { self?.refit() }
        }
        let size = hosting.fittingSize

        let card = CardPanel(
            contentRect: NSRect(origin: .zero, size: size),
            styleMask: [.borderless, .nonactivatingPanel],
            backing: .buffered,
            defer: false
        )
        card.isFloatingPanel = true
        card.level = parent.level
        card.backgroundColor = .clear
        card.isOpaque = false
        card.hasShadow = true
        card.hidesOnDeactivate = false
        card.isMovable = false
        card.isReleasedWhenClosed = false
        card.collectionBehavior = [.transient, .ignoresCycle, .fullScreenAuxiliary, .moveToActiveSpace]
        card.animationBehavior = .utilityWindow
        card.appearance = parent.effectiveAppearance
        card.contentView = hosting

        // Next to the panel, at the height of the line. The left side first:
        // the menu bar items are at the right end of the screen.
        let screen = parent.screen?.visibleFrame ?? NSScreen.main?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        let gap: CGFloat = 6
        let panelLeft = parent.frame.minX + MenuPanel.margin
        let panelRight = parent.frame.maxX - MenuPanel.margin
        var x = panelLeft - gap - size.width + Self.margin
        if x + Self.margin < screen.minX + 4 {
            x = panelRight + gap - Self.margin
        }
        var y = line.maxY + 12 + Self.margin - size.height
        y = max(screen.minY + 4 - Self.margin, min(y, screen.maxY - size.height + Self.margin))
        card.setFrame(NSRect(x: x.rounded(), y: y.rounded(), width: size.width, height: size.height), display: true)

        parent.addChildWindow(card, ordered: .above)
        card.orderFront(nil)
        window = card
        self.owner = owner
    }
}

/// The window of the card. It never takes the keyboard from the panel.
private final class CardPanel: NSPanel {
    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }
}

/// Tells the card when the pointer is on it, also while Salvo is not the
/// active app.
private final class CardHostingView: NSHostingView<AnyView> {
    var onPointer: ((Bool) -> Void)?
    var onSizeChange: (() -> Void)?
    private var area: NSTrackingArea?

    required init(rootView: AnyView) {
        super.init(rootView: rootView)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("CardHostingView is made in code.")
    }

    override func invalidateIntrinsicContentSize() {
        super.invalidateIntrinsicContentSize()
        onSizeChange?()
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let area { removeTrackingArea(area) }
        let fresh = NSTrackingArea(rect: .zero, options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect], owner: self, userInfo: nil)
        addTrackingArea(fresh)
        area = fresh
    }

    override func mouseEntered(with event: NSEvent) {
        super.mouseEntered(with: event)
        onPointer?(true)
    }

    override func mouseExited(with event: NSEvent) {
        super.mouseExited(with: event)
        onPointer?(false)
    }
}
