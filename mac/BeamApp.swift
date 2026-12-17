// Beam for Mac: a menu-bar icon and a native window around the Beam agent
// (the Go program "beam" next to this one in Beam.app/Contents/MacOS), which
// does all the work and serves the window's page on 127.0.0.1:47800.
//
// Build: swiftc -O -o BeamApp BeamApp.swift   (see .github/workflows/mac.yml)

import Cocoa
import WebKit

let appVersion = Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? ""

let agentURL = URL(string: "http://127.0.0.1:47800/")!

final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKUIDelegate, WKNavigationDelegate {
    var statusItem: NSStatusItem!
    var window: NSWindow?
    var webView: WKWebView?
    var statusLine: NSMenuItem!
    var timer: Timer?

    var bundleMacOS: URL { Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS") }
    var agentExe: URL { bundleMacOS.appendingPathComponent("beam") }
    var installedApp: URL { FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Applications/Beam.app") }

    func applicationDidFinishLaunching(_ note: Notification) {
        // Opened from Downloads (or anywhere else): install into ~/Applications, which also
        // starts Beam at every login, then hand over to the installed copy.
        if Bundle.main.bundleURL.standardizedFileURL.path != installedApp.standardizedFileURL.path {
            runAgent(["install", "--quiet"], wait: true)
            // Open the installed copy once this one has quit (both share one bundle id).
            let p = Process()
            p.executableURL = URL(fileURLWithPath: "/bin/sh")
            p.arguments = ["-c", "sleep 1; open \"$0\"", installedApp.path]
            try? p.run()
            NSApp.terminate(nil)
            return
        }
        setupStatusItem()
        ensureAgent()
        timer = Timer.scheduledTimer(withTimeInterval: 3, repeats: true) { [weak self] _ in self?.refreshStatus() }
        refreshStatus()
        if !CommandLine.arguments.contains("--background") {
            showWindow()
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showWindow()
        return true
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    // MARK: agent

    @discardableResult
    func runAgent(_ args: [String], wait: Bool = false) -> Process? {
        let p = Process()
        p.executableURL = agentExe
        p.arguments = args
        do { try p.run() } catch { return nil }
        if wait { p.waitUntilExit() }
        return p
    }

    func call(_ path: String, method: String = "GET", body: Data? = nil, done: ((Data?) -> Void)? = nil) {
        var req = URLRequest(url: agentURL.appendingPathComponent(path))
        req.httpMethod = method
        req.timeoutInterval = 2
        req.setValue("1", forHTTPHeaderField: "X-Beam-Local")
        if let body = body {
            req.httpBody = body
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        URLSession.shared.dataTask(with: req) { data, resp, _ in
            let ok = (resp as? HTTPURLResponse).map { (200..<300).contains($0.statusCode) } ?? false
            DispatchQueue.main.async { done?(ok ? data : nil) }
        }.resume()
    }

    // The agent is normally kept running by launchd; start it ourselves if it isn't.
    func ensureAgent() {
        call("api/local/ping") { [weak self] data in
            if data == nil { self?.runAgent(["run"]) }
        }
    }

    // MARK: menu bar

    func setupStatusItem() {
        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        if let b = statusItem.button {
            let img = NSImage(systemSymbolName: "bolt.fill", accessibilityDescription: "Beam")
            img?.isTemplate = true
            b.image = img
            b.toolTip = appVersion.isEmpty ? "Beam" : "Beam \(appVersion)"
        }
        let menu = NSMenu()
        menu.addItem(withTitle: "Open Beam", action: #selector(openBeam), keyEquivalent: "")
        menu.addItem(withTitle: "Received Files", action: #selector(openDownloads), keyEquivalent: "")
        menu.addItem(withTitle: "Send Clipboard Text", action: #selector(sendClipboard), keyEquivalent: "")
        menu.addItem(.separator())
        statusLine = menu.addItem(withTitle: "Starting…", action: nil, keyEquivalent: "")
        statusLine.isEnabled = false
        let verLine = menu.addItem(withTitle: "Version \(appVersion)", action: nil, keyEquivalent: "")
        verLine.isEnabled = false
        menu.addItem(.separator())
        menu.addItem(withTitle: "Quit Beam", action: #selector(quitBeam), keyEquivalent: "q")
        for item in menu.items { item.target = self }
        statusItem.menu = menu
    }

    func refreshStatus() {
        call("api/local/state") { [weak self] data in
            guard let self = self else { return }
            guard let data = data,
                  let js = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
                self.statusLine.title = "Beam is starting…"
                self.ensureAgent()
                return
            }
            let peers = js["peers"] as? [[String: Any]] ?? []
            let online = peers.filter { ($0["paired"] as? Bool ?? false) && ($0["online"] as? Bool ?? false) }.count
            let pending = (js["pair_in"] as? [Any])?.count ?? 0
            if pending > 0 {
                self.statusLine.title = "Pairing request waiting"
            } else {
                self.statusLine.title = online == 0 ? "No other computer online" : online == 1 ? "1 computer online" : "\(online) computers online"
            }
        }
    }

    @objc func openBeam() { showWindow() }
    @objc func sendClipboard() { call("api/local/text/clipboard", method: "POST", body: Data("{}".utf8)) }
    @objc func openDownloads() { call("api/local/open-downloads", method: "POST", body: Data("{}".utf8)) }
    @objc func quitBeam() {
        call("api/local/quit", method: "POST", body: Data("{}".utf8)) { _ in exit(0) }
        DispatchQueue.main.asyncAfter(deadline: .now() + 2) { exit(0) }
    }

    // MARK: window

    func showWindow() {
        if window == nil {
            let cfg = WKWebViewConfiguration()
            cfg.websiteDataStore = .default()
            let wv = WKWebView(frame: .zero, configuration: cfg)
            wv.uiDelegate = self
            wv.navigationDelegate = self
            wv.setValue(false, forKey: "drawsBackground") // no white flash before the page paints
            let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1000, height: 760),
                             styleMask: [.titled, .closable, .miniaturizable, .resizable],
                             backing: .buffered, defer: false)
            w.title = appVersion.isEmpty ? "Beam" : "Beam \(appVersion)"
            w.minSize = NSSize(width: 560, height: 460)
            w.contentView = wv
            w.isReleasedWhenClosed = false
            w.delegate = self
            w.center()
            w.setFrameAutosaveName("BeamMain")
            window = w
            webView = wv
            wv.load(URLRequest(url: agentURL))
        } else if webView?.url == nil {
            webView?.load(URLRequest(url: agentURL))
        }
        NSApp.setActivationPolicy(.regular) // Dock icon and Cmd-Tab while the window is open
        NSApp.activate(ignoringOtherApps: true)
        window?.makeKeyAndOrderFront(nil)
    }

    func windowWillClose(_ notification: Notification) {
        NSApp.setActivationPolicy(.accessory) // back to menu bar only
    }

    // The agent may still be starting: retry instead of showing an error page.
    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        ensureAgent()
        DispatchQueue.main.asyncAfter(deadline: .now() + 1) { webView.load(URLRequest(url: agentURL)) }
    }

    // Links that leave Beam open in the browser.
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction, decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        if let u = action.request.url, u.host != "127.0.0.1", u.scheme?.hasPrefix("http") == true {
            NSWorkspace.shared.open(u)
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.allow)
    }

    // "Send files" / "Send folder" buttons.
    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping ([URL]?) -> Void) {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.canChooseDirectories = parameters.allowsDirectories
        panel.canChooseFiles = !parameters.allowsDirectories
        panel.prompt = "Send"
        if let w = window {
            panel.beginSheetModal(for: w) { r in completionHandler(r == .OK ? panel.urls : nil) }
        } else {
            completionHandler(panel.runModal() == .OK ? panel.urls : nil)
        }
    }

    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping () -> Void) {
        let a = NSAlert()
        a.messageText = message
        a.runModal()
        completionHandler()
    }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.setActivationPolicy(.accessory)

// Standard Edit menu so copy and paste work in the window.
let mainMenu = NSMenu()
let appItem = NSMenuItem()
mainMenu.addItem(appItem)
let appMenu = NSMenu()
appMenu.addItem(withTitle: "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
appMenu.addItem(withTitle: "Hide Beam", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
appItem.submenu = appMenu
let editItem = NSMenuItem()
mainMenu.addItem(editItem)
let editMenu = NSMenu(title: "Edit")
editMenu.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
editMenu.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
editMenu.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
editMenu.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
editItem.submenu = editMenu
app.mainMenu = mainMenu

app.run()
