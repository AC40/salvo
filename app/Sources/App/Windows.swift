import AppKit
import SwiftUI

/// The app's windows: the main window, Settings and the first-run setup.
///
/// Salvo is a menu bar app first. It has no Dock icon while only the menu bar
/// item is in use, and gets one while a window is open: a window that you
/// cannot reach with Command-Tab or the Dock is easy to lose behind other
/// apps, and an icon that sits in the Dock all day for a tool that "just
/// works" is noise.
@MainActor
final class WindowManager: NSObject, NSWindowDelegate {
    private let app: AppModel
    private var main: NSWindow?
    private var settings: NSWindow?
    private var onboarding: NSWindow?

    init(app: AppModel) {
        self.app = app
    }

    var hasVisibleWindow: Bool {
        [main, settings, onboarding].contains { $0?.isVisible == true }
    }

    func showMain() {
        if main == nil {
            let window = NSWindow(
                contentRect: NSRect(x: 0, y: 0, width: 1000, height: 680),
                styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
                backing: .buffered,
                defer: false
            )
            let controller = NSHostingController(rootView: MainView().environment(app))
            controller.sceneBridgingOptions = [.all]
            window.contentViewController = controller
            window.title = "Salvo"
            window.toolbarStyle = .unified
            // The page's own ground goes up to the top edge.
            window.titlebarAppearsTransparent = true
            window.titlebarSeparatorStyle = .none
            window.minSize = NSSize(width: 860, height: 560)
            window.setContentSize(NSSize(width: 1000, height: 680))
            window.center()
            window.setFrameAutosaveName(app.isDemo ? "SalvoMainDemo" : "SalvoMain")
            window.isReleasedWhenClosed = false
            window.tabbingMode = .disallowed
            window.delegate = self
            main = window
        }
        present(main)
        app.store.setAttention("window", true)
        app.store.loadForWindow()
    }

    func showSettings() {
        if settings == nil {
            let window = NSWindow(
                contentRect: NSRect(x: 0, y: 0, width: SettingsView.width, height: 640),
                styleMask: [.titled, .closable, .miniaturizable],
                backing: .buffered,
                defer: false
            )
            // The window is as tall as the page, so nothing scrolls on a
            // normal screen. On a small screen the page scrolls. The page
            // says when its height changes: a path arrives, an error shows.
            let page = SettingsView { [weak self] height in
                DispatchQueue.main.async { self?.fitSettings(to: height) }
            }
            let controller = NSHostingController(rootView: page.environment(app))
            window.contentViewController = controller
            window.title = "Settings"
            window.titlebarAppearsTransparent = true
            window.backgroundColor = NSColor(Color.canvas)
            window.isReleasedWhenClosed = false
            window.delegate = self
            settings = window
            controller.view.layoutSubtreeIfNeeded()
            fitSettings(to: controller.view.fittingSize.height)
            window.center()
        }
        present(settings)
        app.store.loadForWindow()
    }

    /// Makes the settings window as tall as its page, up to the height of
    /// the screen. The top edge stays where it is.
    private func fitSettings(to pageHeight: CGFloat) {
        guard let window = settings, pageHeight > 300, pageHeight < 2000 else { return }
        let room = ((window.screen ?? NSScreen.main)?.visibleFrame.height ?? 800) - 16
        var frame = window.frameRect(forContentRect: NSRect(x: 0, y: 0, width: SettingsView.width, height: pageHeight.rounded(.up)))
        frame.size.height = min(frame.height, room)
        guard abs(frame.height - window.frame.height) > 0.5 || abs(frame.width - window.frame.width) > 0.5 else { return }
        frame.origin = NSPoint(x: window.frame.minX, y: window.frame.maxY - frame.height)
        window.setFrame(frame, display: true, animate: window.isVisible)
    }

    func showOnboarding() {
        if onboarding == nil {
            let window = NSWindow(
                contentRect: NSRect(origin: .zero, size: OnboardingView.size),
                styleMask: [.titled, .closable, .fullSizeContentView],
                backing: .buffered,
                defer: false
            )
            let root = OnboardingView { [weak self] in
                self?.onboarding?.close()
            }
            .environment(app)
            window.contentViewController = NSHostingController(rootView: root)
            window.title = "Set Up Salvo"
            window.backgroundColor = NSColor(Color.canvas)
            window.titleVisibility = .hidden
            window.titlebarAppearsTransparent = true
            window.isMovableByWindowBackground = true
            window.setContentSize(OnboardingView.size)
            window.center()
            window.isReleasedWhenClosed = false
            window.delegate = self
            onboarding = window
        }
        present(onboarding)
        app.store.setAttention("onboarding", true)
    }

    private func present(_ window: NSWindow?) {
        guard let window else { return }
        if NSApp.activationPolicy() != .regular {
            NSApp.setActivationPolicy(.regular)
        }
        NSApp.activate()
        window.makeKeyAndOrderFront(nil)
    }

    func windowWillClose(_ notification: Notification) {
        guard let window = notification.object as? NSWindow else { return }
        if window === main {
            app.store.setAttention("window", false)
            app.sheet = nil
        }
        if window === onboarding {
            app.store.setAttention("onboarding", false)
            // The setup makes a new view next time, so that it starts over.
            onboarding = nil
        }
        // After this window is gone: no window, no Dock icon.
        DispatchQueue.main.async { [self] in
            if !hasVisibleWindow {
                NSApp.setActivationPolicy(.accessory)
            }
        }
    }
}

/// The menu bar of the app itself, shown while a window is open.
@MainActor
enum MainMenu {
    static func make(target: AppDelegate) -> NSMenu {
        let menu = NSMenu()

        let appMenu = NSMenu()
        appMenu.addItem(withTitle: "About Salvo", action: #selector(AppDelegate.showAbout), keyEquivalent: "").target = target
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Settings…", action: #selector(AppDelegate.showSettings), keyEquivalent: ",").target = target
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Hide Salvo", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        let others = appMenu.addItem(withTitle: "Hide Others", action: #selector(NSApplication.hideOtherApplications(_:)), keyEquivalent: "h")
        others.keyEquivalentModifierMask = [.command, .option]
        appMenu.addItem(withTitle: "Show All", action: #selector(NSApplication.unhideAllApplications(_:)), keyEquivalent: "")
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Quit Salvo", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        menu.addItem(submenu: appMenu, title: "Salvo")

        let file = NSMenu(title: "File")
        file.addItem(withTitle: "New Machine…", action: #selector(AppDelegate.newMachine), keyEquivalent: "n").target = target
        file.addItem(withTitle: "Add Existing Server…", action: #selector(AppDelegate.addServer), keyEquivalent: "").target = target
        file.addItem(.separator())
        file.addItem(withTitle: "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        menu.addItem(submenu: file, title: "File")

        let edit = NSMenu(title: "Edit")
        edit.addItem(withTitle: "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        let redo = edit.addItem(withTitle: "Redo", action: Selector(("redo:")), keyEquivalent: "z")
        redo.keyEquivalentModifierMask = [.command, .shift]
        edit.addItem(.separator())
        edit.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        edit.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        edit.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        edit.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        menu.addItem(submenu: edit, title: "Edit")

        let view = NSMenu(title: "View")
        view.addItem(withTitle: "Machines", action: #selector(AppDelegate.showMachines), keyEquivalent: "1").target = target
        view.addItem(withTitle: "Costs", action: #selector(AppDelegate.showCosts), keyEquivalent: "2").target = target
        view.addItem(withTitle: "Clouds", action: #selector(AppDelegate.showClouds), keyEquivalent: "3").target = target
        view.addItem(withTitle: "Health", action: #selector(AppDelegate.showHealth), keyEquivalent: "4").target = target
        menu.addItem(submenu: view, title: "View")

        let window = NSMenu(title: "Window")
        window.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        window.addItem(withTitle: "Zoom", action: #selector(NSWindow.performZoom(_:)), keyEquivalent: "")
        window.addItem(.separator())
        window.addItem(withTitle: "Salvo", action: #selector(AppDelegate.showMainWindow), keyEquivalent: "0").target = target
        menu.addItem(submenu: window, title: "Window")
        NSApp.windowsMenu = window

        let help = NSMenu(title: "Help")
        help.addItem(withTitle: "Check the Setup", action: #selector(AppDelegate.showHealth), keyEquivalent: "").target = target
        help.addItem(withTitle: "Set Up Salvo Again…", action: #selector(AppDelegate.showOnboarding), keyEquivalent: "").target = target
        menu.addItem(submenu: help, title: "Help")
        NSApp.helpMenu = help

        return menu
    }
}

private extension NSMenu {
    func addItem(submenu: NSMenu, title: String) {
        let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        submenu.title = title
        item.submenu = submenu
        addItem(item)
    }
}
