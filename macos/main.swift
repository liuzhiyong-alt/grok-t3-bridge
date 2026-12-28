// 外层应用只管理登录项及窗口唤起，不拥有数据库或网络连接。
import AppKit
import ServiceManagement
import Security

// 临时签名没有团队标识。注册即使返回成功，系统也可能持续拒绝实际启动。
func hasTeamIdentity() -> Bool {
    var code: SecCode?
    guard SecCodeCopySelf([], &code) == errSecSuccess, let current = code else { return false }
    var fixed: SecStaticCode?
    guard SecCodeCopyStaticCode(current, [], &fixed) == errSecSuccess, let fixed else { return false }
    var info: CFDictionary?
    guard SecCodeCopySigningInformation(fixed, SecCSFlags(rawValue: kSecCSSigningInformation), &info) == errSecSuccess else { return false }
    return (info as? [String: Any])?[kSecCodeInfoTeamIdentifier as String] != nil
}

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

let agent = PersonalAgent(executable: helper.appendingPathComponent("Contents/MacOS/BridgeHelper"))
let signed = hasTeamIdentity()

// 等待已有 Helper 正常退出，避免 launchd 拉起的实例因文件锁冲突提前返回。
func waitForExit() throws {
    guard CommandLine.arguments.count == 3, let pid = Int32(CommandLine.arguments[2]), pid > 1 else { return }
    for _ in 0..<120 {
        if kill(pid, 0) != 0 { return }
        Thread.sleep(forTimeInterval: 0.1)
    }
    throw PersonalAgent.Failure.bootout
}

// 打开系统托管的 Helper，等待它在 Launch Services 注册后再唤起窗口。
func activateManaged() {
    for _ in 0..<120 {
        if let app = NSRunningApplication.runningApplications(withBundleIdentifier: "app.grokt3.bridge.helper").first, app.isFinishedLaunching {
            launch()
            return
        }
        Thread.sleep(forTimeInterval: 0.1)
    }
    alert("后台没有在预期时间内就绪。请检查钥匙串和登录项权限。")
}

do {
    switch action {
    case "updated":
        try waitForExit()
        if !signed && agent.status() == "enabled" {
            guard agent.start() else { throw PersonalAgent.Failure.bootstrap }
            activateManaged()
        } else { launch() }
    case "status": print(signed ? state() : agent.status())
    case "enable":
        try waitForExit()
        if signed {
            if state() == "disabled" || state() == "unavailable" { try service.register() }
            if state() == "approval" { SMAppService.openSystemSettingsLoginItems() }
            print(state())
        } else {
            try agent.install()
            print(agent.status())
        }
        if CommandLine.arguments.count == 3 {
            if signed && state() != "enabled" { launch() } else { activateManaged() }
        }
    case "disable", "unregister":
        try waitForExit()
        if signed {
            if state() == "enabled" || state() == "approval" { try service.unregister() }
        } else { try agent.remove() }
        if action == "disable" { launch() }
    default:
        if host.path.hasPrefix("/Volumes/") || host.path.contains("/AppTranslocation/") {
            alert("请先把应用拖入「应用程序」再打开。")
        } else if !signed && agent.status() == "enabled" {
            guard agent.start() else { throw PersonalAgent.Failure.bootstrap }
            activateManaged()
        } else { launch() }
    }
} catch {
    if CommandLine.arguments.count == 3 {
        alert(error.localizedDescription)
        launch()
    }
    print(error.localizedDescription)
    exit(1)
}
