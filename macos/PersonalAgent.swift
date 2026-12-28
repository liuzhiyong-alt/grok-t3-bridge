// 个人临时签名版使用当前用户的图形会话域。只管理本应用独有的 plist。
import Foundation

struct PersonalAgent {
    let executable: URL
    let label = "app.grokt3.bridge.personal"
    let domain = "gui/\(getuid())"
    var target: String { domain + "/" + label }
    var file: URL {
        FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent("Library/LaunchAgents/\(label).plist")
    }

    // ctl 不经 shell 传递路径，避免空格、引号和环境展开改变参数。
    private func ctl(_ arguments: String...) -> Bool {
        let child = Process()
        child.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        child.arguments = arguments
        child.standardOutput = FileHandle.nullDevice
        child.standardError = FileHandle.nullDevice
        do {
            try child.run()
            child.waitUntilExit()
            return child.terminationStatus == 0
        } catch { return false }
    }

    // status 同时核对注册状态和路径。系统停用、应用移动都需要显式处理。
    func status() -> String {
        guard FileManager.default.fileExists(atPath: file.path) else { return "disabled" }
        guard let value = NSDictionary(contentsOf: file),
              value["Label"] as? String == label,
              let args = value["ProgramArguments"] as? [String],
              args.first == executable.path else { return "moved" }
        return ctl("print", target) ? "enabled" : "inactive"
    }

    // install 写入后由 launchd 立即启动。正常退出不重启，异常结束交给系统节流恢复。
    func install() throws {
        if status() == "enabled" { return }
        if status() == "moved" { throw Failure.moved }
        let manager = FileManager.default
        try manager.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true)
        let config: [String: Any] = [
            "Label": label, "ProgramArguments": [executable.path, "--managed"],
            "RunAtLoad": true, "KeepAlive": ["SuccessfulExit": false],
            "ThrottleInterval": 5, "LimitLoadToSessionType": "Aqua",
            "ProcessType": "Interactive", "AssociatedBundleIdentifiers": ["app.grokt3.bridge"]
        ]
        let data = try PropertyListSerialization.data(fromPropertyList: config, format: .xml, options: 0)
        let created = !manager.fileExists(atPath: file.path)
        try data.write(to: file, options: .atomic)
        if !ctl("bootstrap", domain, file.path) {
            if created { try? manager.removeItem(at: file) }
            throw Failure.bootstrap
        }
    }

    // start 在菜单正常退出后，允许用户主动重新打开。绝不覆盖系统禁用状态。
    func start() -> Bool { ctl("kickstart", target) }

    // remove 只停用本产品配置，不修改其他应用的登录项。
    func remove() throws {
        if ctl("print", target) && !ctl("bootout", target) { throw Failure.bootout }
        if FileManager.default.fileExists(atPath: file.path) {
            guard let value = NSDictionary(contentsOf: file), value["Label"] as? String == label else {
                throw Failure.moved
            }
            try FileManager.default.removeItem(at: file)
        }
    }

    enum Failure: LocalizedError {
        case moved, bootstrap, bootout
        var errorDescription: String? {
            switch self {
            case .moved: return "启动项与安装路径不匹配。请先核对原应用并关闭旧登录项。"
            case .bootstrap: return "无法载入当前用户的登录项，请检查系统设置中的后台运行许可。"
            case .bootout: return "登录项仍在运行，请检查系统设置后重试。"
            }
        }
    }
}
