// 外层应用只管理登录项及窗口唤起，不拥有数据库或网络连接。
import AppKit
import ServiceManagement

let host = Bundle.main.bundleURL
let helper = host.appendingPathComponent("Contents/Library/LoginItems/BridgeHelper.app")
let service = SMAppService.loginItem(identifier: "app.grokt3.bridge.helper")
let action = CommandLine.arguments.dropFirst().first ?? "open"

// state 使用系统实际状态，避免用户在系统设置停用后被自动重注册。
func state() -> String {
    switch service.status {
    case .enabled: return "enabled"
    case .requiresApproval: return "approval"
    case .notRegistered: return "disabled"
    default: return "unavailable"
    }
}

// alert 仅在用户主动操作时展示可恢复的错误。
func alert(_ message: String) {
    NSApplication.shared.activate(ignoringOtherApps: true)
    let box = NSAlert()
    box.messageText = "Grok T3 Bridge"
    box.informativeText = message
    box.runModal()
}

// launch 使用 Launch Services 唤起已有实例。Helper 自己负责单实例锁。
func launch() {
    let config = NSWorkspace.OpenConfiguration()
    config.arguments = ["--show"]
    NSWorkspace.shared.openApplication(at: helper, configuration: config) { _, error in
        if let error { alert(error.localizedDescription); exit(1) }
        exit(0)
    }
    RunLoop.main.run()
}

do {
    switch action {
    case "status": print(state())
    case "enable":
        if state() == "disabled" || state() == "unavailable" { try service.register() }
        if state() == "approval" { SMAppService.openSystemSettingsLoginItems() }
        print(state())
    case "disable":
        if state() == "enabled" || state() == "approval" { try service.unregister() }
        launch()
    case "unregister":
        if state() == "enabled" || state() == "approval" { try service.unregister() }
    default:
        if host.path.hasPrefix("/Volumes/") || host.path.contains("/AppTranslocation/") {
            alert("请先把应用拖入「应用程序」再打开。")
        } else { launch() }
    }
} catch {
    print(error.localizedDescription)
    exit(1)
}
