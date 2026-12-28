package update

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPublishedUpgrade 仅显式指定旧版时运行。复制真实应用，在隔离目录下载并安装最新正式版。
func TestPublishedUpgrade(t *testing.T) {
	old := os.Getenv("BRIDGE_TEST_OLD_APP")
	if old == "" {
		t.Skip("需要旧版应用和已登录的 GitHub CLI")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	target := filepath.Join(t.TempDir(), bundleName)
	if out, err := exec.CommandContext(ctx, "/usr/bin/ditto", old, target).CombinedOutput(); err != nil {
		t.Fatalf("复制旧版失败 %v %s", err, out)
	}
	current := bundleVersion(t, target)
	m, err := NewManager(Options{Version: current, DataDir: t.TempDir(), Executable: filepath.Join(target, "Contents/MacOS/Grok T3 Bridge"), Config: Config{AutoDownload: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	candidate := m.Status()
	if candidate.State != "ready" || !newerVersion(candidate.NewVersion, current) {
		t.Fatalf("没有可安装的新版 %s %s", current, candidate.State)
	}
	if err = m.ApplyApproved(ctx, candidate, nil); err != nil {
		t.Fatal(err)
	}
	if got := bundleVersion(t, target); got != candidate.NewVersion {
		t.Fatalf("安装版本异常 %s", got)
	}
	// 执行实际更新后的连接器，检查嵌套签名、执行权限和版本一致性。
	cmd := exec.CommandContext(ctx, filepath.Join(target, "Contents/MacOS/grok-t3-mcp"))
	cmd.Stdin = strings.NewReader("{\"id\":1,\"method\":\"initialize\"}\n")
	out, err := cmd.Output()
	var reply struct {
		Result struct{ ServerInfo struct{ Version string } }
	}
	if err != nil || json.Unmarshal(out, &reply) != nil || reply.Result.ServerInfo.Version != candidate.NewVersion {
		t.Fatal("升级后连接器握手失败", err)
	}
	t.Logf("GitHub Release %s → %s，校验并替换 %d 字节，MCP 握手通过", current, candidate.NewVersion, candidate.Total)
}

// bundleVersion 从实际安装包取版本，不模拟候选版本或修改发布清单。
func bundleVersion(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", filepath.Join(root, "Contents/Info.plist")).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
