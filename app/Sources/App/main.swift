import AppKit

// Salvo is a menu bar app first. AppKit runs the app, so that the menu bar
// item, the panel and the windows are under full control; all content is SwiftUI.
let delegate = AppDelegate()
let application = NSApplication.shared
application.delegate = delegate
application.run()
