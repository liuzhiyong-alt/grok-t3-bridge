package tasks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// TestWorkspaceAdditionUsesLatestDefaultBase 验证补仓用本次基线，并保留原工作树及在途改动。
func TestWorkspaceAdditionUsesLatestDefaultBase(t *testing.T) {
	e, _ := testEngine(t)
	e.client = workspaceTestClient(t)
	codeRoot, workRoot := t.TempDir(), t.TempDir()
	if err := e.Configure(func(c *Config) error {
		c.CodeRoot, c.WorkRoot = codeRoot, workRoot
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	firstRemote := cloneWorkspaceTestRepo(t, codeRoot, "first")
	secondRemote := cloneWorkspaceTestRepo(t, codeRoot, "second")
	release := runWorkspaceTestGit(t, firstRemote, "rev-parse", "release")
	// 在源检出已克隆后推进远端，补仓时必须获取最新主干。
	main := commitWorkspaceTestRepo(t, secondRemote, "更新第二仓主干")

	const name, branch = "demand", "feat/demand"
	first := prepareTestWorkspace(t, e, "first", t3.Workspace{
		Name: name, Branch: branch, Base: "origin/release", Repositories: []string{"first"},
	})
	if len(first.Checkouts) != 1 || first.Checkouts[0].Head != release {
		t.Fatalf("首仓未从指定 release 创建: %+v", first.Checkouts)
	}
	draft := filepath.Join(first.Checkouts[0].Path, "draft")
	if err := os.WriteFile(draft, []byte("在途改动"), 0600); err != nil {
		t.Fatal(err)
	}

	added := prepareTestWorkspace(t, e, "add", t3.Workspace{Name: name, Repositories: []string{"second"}})
	if added.Project != first.Project || added.WorkspaceRoot != first.WorkspaceRoot || len(added.Checkouts) != 2 {
		t.Fatalf("补仓未续接原项目及两棵工作树: %+v", added)
	}
	reused, created := added.Checkouts[0], added.Checkouts[1]
	if created.Head != main || created.Branch != branch || created.Reused {
		t.Fatalf("第二仓应从最新远端主干 %s 新建，实际为 %+v", main, created)
	}
	if !reused.Reused || !reused.Dirty || reused.Path != first.Checkouts[0].Path ||
		reused.Head != release || reused.Branch != branch {
		t.Fatalf("首仓应保留原工作树和改动，实际为 %+v", reused)
	}
	if data, err := os.ReadFile(draft); err != nil || string(data) != "在途改动" {
		t.Fatalf("首仓在途改动未保留: %q, %v", data, err)
	}
}

// prepareTestWorkspace 通过实际任务入口提交准备请求，执行准备阶段并读取持久化回执。
func prepareTestWorkspace(t *testing.T, e *Engine, request string, workspace t3.Workspace) View {
	t.Helper()
	queued, err := e.Call("workspace_prepare", Input{Request: request, Workspace: &workspace})
	if err != nil {
		t.Fatal(err)
	}
	j, ok := e.claim(nil, true)
	if !ok || j.State != "preparing" {
		t.Fatalf("未进入工作区准备阶段: %+v", j)
	}
	e.prepare(t.Context(), e.client, j)
	result, err := e.Call("task_get", Input{Ref: queued.(View).Ref})
	if err != nil {
		t.Fatal(err)
	}
	v := result.(View)
	if v.State != "completed" || v.Thread != "" || v.Run != "" {
		t.Fatalf("工作区未准备完成或意外创建了会话: %+v", v)
	}
	return v
}

// cloneWorkspaceTestRepo 创建带主干和 release 的本地远端，并克隆到源仓库根目录。
func cloneWorkspaceTestRepo(t *testing.T, codeRoot, name string) string {
	t.Helper()
	remote := t.TempDir()
	runWorkspaceTestGit(t, remote, "init", "-b", "main")
	commitWorkspaceTestRepo(t, remote, name+" 的 release 基线")
	runWorkspaceTestGit(t, remote, "branch", "release")
	commitWorkspaceTestRepo(t, remote, name+" 的主干")
	runWorkspaceTestGit(t, codeRoot, "clone", remote, name)
	return remote
}

// commitWorkspaceTestRepo 创建测试提交并返回其 Git 对象 ID。
func commitWorkspaceTestRepo(t *testing.T, repo, message string) string {
	t.Helper()
	runWorkspaceTestGit(t, repo, "-c", "user.name=Workspace Test", "-c", "user.email=workspace@example.invalid",
		"-c", "commit.gpgSign=false", "commit", "--allow-empty", "-m", message)
	return runWorkspaceTestGit(t, repo, "rev-parse", "HEAD")
}

// runWorkspaceTestGit 运行真实 Git，并在失败时报告命令输出。
func runWorkspaceTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// workspaceTestClient 用回环服务模拟 T3 项目登记，工作树和任务记录仍经过实际准备流程。
func workspaceTestClient(t *testing.T) *t3.Client {
	t.Helper()
	var mu sync.Mutex
	var project struct {
		ID, WorkspaceRoot string
		TrackedFolders    json.RawMessage
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params struct {
				Name      string
				Arguments struct {
					WorkspaceRoot  string
					TrackedFolders json.RawMessage
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		var result any
		switch req.Params.Name {
		case "t3_project_list":
			projects := []any{}
			if project.ID != "" {
				projects = append(projects, project)
			}
			result = map[string]any{"projects": projects}
		case "t3_project_create":
			project.ID = "workspace-test"
			project.WorkspaceRoot = req.Params.Arguments.WorkspaceRoot
			project.TrackedFolders = req.Params.Arguments.TrackedFolders
			result = project
		case "t3_project_read":
			result = project
		case "t3_project_update":
			project.TrackedFolders = req.Params.Arguments.TrackedFolders
			result = project
		default:
			t.Errorf("仅初始化时出现预期外的 T3 请求 %s", req.Params.Name)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": 1, "result": map[string]any{"structuredContent": result},
		})
	}))
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(origin.Port())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("T3CODE_HOME", dir)
	runtimeDir := filepath.Join(dir, "userdata")
	if err := os.Mkdir(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version": 1, "pid": os.Getpid(), "port": port, "origin": server.URL, "startedAt": time.Now().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "server-runtime.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return t3.New(t3.Auth{Origin: server.URL, Token: "workspace-test"})
}
