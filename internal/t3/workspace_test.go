package t3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestPrepareWorkspaceRemoteAndRetry 验证远端主干、多仓、注册失败重试和并发复用。
func TestPrepareWorkspaceRemoteAndRetry(t *testing.T) {
	codeRoot, workRoot := t.TempDir(), t.TempDir()
	seed := initWorkspaceRepo(t, filepath.Join(t.TempDir(), "seed"), "main")
	main := runTestWorkspaceGit(t, seed, "rev-parse", "HEAD")
	remote := filepath.Join(t.TempDir(), "tv-zone-origin.git")
	runTestWorkspaceGit(t, seed, "init", "--bare", "-b", "main", remote)
	runTestWorkspaceGit(t, seed, "push", remote, "main")
	backend := filepath.Join(codeRoot, "tv-zone-backend")
	runTestWorkspaceGit(t, codeRoot, "clone", remote, backend)
	runTestWorkspaceGit(t, seed, "switch", "-c", "trunk")
	runTestWorkspaceGit(t, seed, "commit", "--allow-empty", "-m", "trunk")
	trunk := runTestWorkspaceGit(t, seed, "rev-parse", "HEAD")
	runTestWorkspaceGit(t, seed, "push", remote, "trunk")
	runTestWorkspaceGit(t, remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	frontend := filepath.Join("group", "frontend")
	srcFrontend := initWorkspaceRepo(t, filepath.Join(codeRoot, frontend), "master")
	local := runTestWorkspaceGit(t, srcFrontend, "rev-parse", "HEAD")

	mcp := &workspaceTestMCP{failCreate: true}
	c := newWorkspaceTestClient(t, mcp)
	ctx := context.Background()
	input := Workspace{Name: "订单导出", Branch: "feat/export", Repositories: []string{"tv-zone-backend", frontend}}
	failed, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, input)
	if err == nil || !strings.Contains(err.Error(), "工作树已准备，T3 尚未确认登记") || failed.ProjectID != "" {
		t.Fatalf("T3 登记失败时应明确区分本地准备与 T3 状态: %+v, %v", failed, err)
	}
	root := filepath.Join(workRoot, input.Name)
	backendTree := filepath.Join(root, input.Repositories[0])
	if len(failed.Checkouts) != 2 || failed.Checkouts[0].Head != trunk || failed.Checkouts[1].Head != local ||
		failed.Checkouts[0].Dirty || failed.Checkouts[0].Reused || !sameProjectPath(failed.Checkouts[0].Path, backendTree) {
		t.Fatalf("登记失败时丢失已准备的工作树状态: %+v", failed.Checkouts)
	}
	assertWorkspaceCheckout(t, backendTree, input.Branch, trunk)
	assertWorkspaceCheckout(t, filepath.Join(root, frontend), input.Branch, local)
	if _, err := os.Stat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("需求父目录被初始化成 Git 仓库: %v", err)
	}
	edit := filepath.Join(backendTree, "draft")
	if err := os.WriteFile(edit, []byte("保留改动"), 0600); err != nil {
		t.Fatal(err)
	}

	type result struct {
		workspace WorkspacePreparation
		err       error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			ws, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, input)
			results <- result{workspace: ws, err: err}
		}()
	}
	var ws Workspace
	for range 2 {
		got := <-results
		if got.err != nil || got.workspace.ProjectID != "project-1" || !sameProjectPath(got.workspace.Root, root) {
			t.Fatalf("工作区重试结果 %+v", got)
		}
		if len(got.workspace.Checkouts) != 2 || !got.workspace.Checkouts[0].Reused || !got.workspace.Checkouts[0].Dirty ||
			got.workspace.Checkouts[0].Branch != input.Branch || got.workspace.Checkouts[1].Dirty {
			t.Fatalf("重试应回读工作树及在途改动: %+v", got.workspace.Checkouts)
		}
		ws = got.workspace.Workspace
	}
	if data, err := os.ReadFile(edit); err != nil || string(data) != "保留改动" {
		t.Fatalf("重试丢失工作树改动: %q, %v", data, err)
	}
	mcp.mu.Lock()
	observedCreates, observedFolders := mcp.creates, len(mcp.folders)
	mcp.mu.Unlock()
	if observedCreates != 2 || observedFolders != 2 {
		t.Fatalf("登记次数 %d，登记工作树数量 %d", observedCreates, observedFolders)
	}
	if project, err := c.FindProject(ctx, ws.Root); err != nil || project.ID != ws.ProjectID {
		t.Fatalf("按普通父目录查找项目: %+v, %v", project, err)
	}
	// 再次准备已有项目时，新仓库应在 T3 里可见，已跟踪的目录不能重复。
	initWorkspaceRepo(t, filepath.Join(codeRoot, "extra"), "main")
	ws.Repositories = append(ws.Repositories, "extra")
	if _, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, ws); err != nil {
		t.Fatal(err)
	}
	if p, err := c.FindProject(ctx, ws.Root); err != nil || len(p.TrackedFolders) != 3 || p.TrackedFolders[2].Name != "extra" {
		t.Fatal("补仓未同步", p, err)
	}
	assertWorkspaceCheckout(t, backend, "main", main)
	if status := runTestWorkspaceGit(t, backend, "status", "--porcelain"); status != "" {
		t.Fatalf("源检出存在改动 %q", status)
	}
	// 同一个源仓库可用于另一需求，已有未检出的需求分支保留原提交。
	runTestWorkspaceGit(t, backend, "branch", "feat/another", main)
	other, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, Workspace{
		Name: "另一个需求", Branch: "feat/another", Repositories: []string{"tv-zone-backend"},
	})
	if err != nil || other.ProjectID != "project-2" {
		t.Fatalf("创建独立需求失败: %+v, %v", other, err)
	}
	assertWorkspaceCheckout(t, filepath.Join(other.Root, "tv-zone-backend"), "feat/another", main)
	assertWorkspaceCheckout(t, backendTree, input.Branch, trunk)

	mcp.mu.Lock()
	mcp.projects = append(mcp.projects, Project{ID: "legacy", WorkspaceRoot: backend})
	mcp.mu.Unlock()
	if legacy, err := c.ResolveProject(ctx, backend); err != nil || legacy.ID != "legacy" || legacy.Base != "origin/main" || !legacy.Remote {
		t.Fatalf("含 tv-zone 名称的旧项目解析失败: %+v, %v", legacy, err)
	}
}

// TestPrepareWorkspaceExplicitBaseAndPartialGit 验证显式基线、部分 Git 成功后续跑与丢失回执。
func TestPrepareWorkspaceExplicitBaseAndPartialGit(t *testing.T) {
	codeRoot, workRoot := t.TempDir(), t.TempDir()
	first := initWorkspaceRepo(t, filepath.Join(codeRoot, "first"), "main")
	second := initWorkspaceRepo(t, filepath.Join(codeRoot, "second"), "main")
	baseFirst := runTestWorkspaceGit(t, first, "rev-parse", "HEAD")
	baseSecond := runTestWorkspaceGit(t, second, "rev-parse", "HEAD")
	runTestWorkspaceGit(t, first, "tag", "baseline")
	runTestWorkspaceGit(t, first, "commit", "--allow-empty", "-m", "new main")
	runTestWorkspaceGit(t, second, "commit", "--allow-empty", "-m", "new main")

	mcp := &workspaceTestMCP{loseCreateReply: true}
	c := newWorkspaceTestClient(t, mcp)
	ctx := context.Background()
	w := Workspace{Name: "second-demand", Branch: "feature/explicit", Base: "refs/tags/baseline", Repositories: []string{"first", "second"}}
	partial, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, w)
	if err == nil || len(partial.Checkouts) != 1 || partial.Checkouts[0].Head != baseFirst || partial.ProjectID != "" {
		t.Fatalf("第二仓失败时应报告已核实的第一仓: %+v, %v", partial, err)
	}
	root := filepath.Join(workRoot, w.Name)
	assertWorkspaceCheckout(t, filepath.Join(root, "first"), w.Branch, baseFirst)
	if _, err := os.Stat(filepath.Join(root, "second")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("缺少显式基线的仓库产生了工作树: %v", err)
	}
	runTestWorkspaceGit(t, second, "tag", "baseline", baseSecond)
	got, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, w)
	if err != nil || got.ProjectID != "project-1" {
		t.Fatalf("重试或登记回执恢复失败: %+v, %v", got, err)
	}
	assertWorkspaceCheckout(t, filepath.Join(root, "second"), w.Branch, baseSecond)
	got.ProjectID = "incorrect"
	if _, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, got.Workspace); err == nil {
		t.Fatal("已绑定的 T3 项目 ID 不一致时应报错")
	}
}

// TestPrepareWorkspaceConflicts 验证普通目录、外部工作树与重复的源仓库路径受到保护。
func TestPrepareWorkspaceConflicts(t *testing.T) {
	codeRoot, workRoot := t.TempDir(), t.TempDir()
	src := initWorkspaceRepo(t, filepath.Join(codeRoot, "repo"), "main")
	mcp := &workspaceTestMCP{}
	c := newWorkspaceTestClient(t, mcp)
	ctx := context.Background()
	w := Workspace{Name: "demand", Branch: "feat/work", Repositories: []string{"repo"}}

	root := filepath.Join(workRoot, w.Name)
	if err := os.MkdirAll(filepath.Join(root, "repo"), 0700); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(root, "repo", "existing.txt")
	if err := os.WriteFile(existing, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, w); err == nil {
		t.Fatal("目的目录属于其他内容时应报错")
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "existing" {
		t.Fatalf("目标原有文件被修改: %q, %v", data, err)
	}
	otherTree := filepath.Join(t.TempDir(), "other")
	runTestWorkspaceGit(t, src, "worktree", "add", "-b", w.Branch, otherTree)
	w.Name = "new-demand"
	if _, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, w); err == nil {
		t.Fatal("分支已在其他工作树中检出时应报错")
	}
	assertWorkspaceCheckout(t, otherTree, w.Branch, runTestWorkspaceGit(t, src, "rev-parse", "HEAD"))
	if _, err := os.Stat(filepath.Join(workRoot, w.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("分支冲突时修改了新需求路径: %v", err)
	}
	w.Repositories = []string{"../outside"}
	if _, err := c.PrepareWorkspace(ctx, codeRoot, workRoot, w); err == nil {
		t.Fatal("允许了越过源目录的相对路径")
	}
}

// TestFindProjectAndLegacyResolve 验证按路径分页过滤项目，并保留旧 Git 基线解析。
func TestFindProjectAndLegacyResolve(t *testing.T) {
	codeRoot := t.TempDir()
	src := initWorkspaceRepo(t, filepath.Join(codeRoot, "tv-zone-personal"), "main")
	ordinary := t.TempDir()
	mcp := &workspaceTestMCP{projects: []Project{
		{ID: "archived", WorkspaceRoot: ordinary, ArchivedAt: "date"},
		{ID: "deleted", WorkspaceRoot: ordinary, DeletedAt: "date"},
		{ID: "current", WorkspaceRoot: ordinary, Title: "same title"},
		{ID: "legacy", WorkspaceRoot: src, Title: "same title"},
	}}
	c := newWorkspaceTestClient(t, mcp)
	ctx := context.Background()
	if got, err := c.FindProject(ctx, ordinary); err != nil || got.ID != "current" {
		t.Fatalf("查找普通项目 %+v, %v", got, err)
	}
	if _, err := c.FindProject(ctx, filepath.Join(codeRoot, "missing")); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("没有报告路径未登记: %v", err)
	}
	if got, err := c.ResolveProject(ctx, src); err != nil || got.ID != "legacy" || got.Base != "main" || got.Remote {
		t.Fatalf("旧入口解析结果 %+v, %v", got, err)
	}
	mcp.mu.Lock()
	mcp.projects = append(mcp.projects, Project{ID: "duplicate", WorkspaceRoot: ordinary})
	mcp.mu.Unlock()
	if _, err := c.FindProject(ctx, ordinary); err == nil || errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("没有报告同一路径的多个项目: %v", err)
	}
}

// initWorkspaceRepo 创建带一个提交的临时 Git 仓库。
func initWorkspaceRepo(t *testing.T, path, branch string) string {
	t.Helper()
	runTestWorkspaceGit(t, t.TempDir(), "init", "-b", branch, path)
	runTestWorkspaceGit(t, path, "-c", "user.name=Workspace Test", "-c", "user.email=workspace@example.invalid", "commit", "--allow-empty", "-m", "initial")
	runTestWorkspaceGit(t, path, "config", "user.name", "Workspace Test")
	runTestWorkspaceGit(t, path, "config", "user.email", "workspace@example.invalid")
	return path
}

// runTestWorkspaceGit 调用真实 Git，失败时输出其诊断。
func runTestWorkspaceGit(t *testing.T, path string, args ...string) string {
	t.Helper()
	out, err := workspaceGit(context.Background(), path, args...)
	if err != nil {
		t.Fatalf("Git %v in %s: %v", args, path, err)
	}
	return out
}

// assertWorkspaceCheckout 从真实工作树读取当前分支和提交。
func assertWorkspaceCheckout(t *testing.T, tree, branch, commit string) {
	t.Helper()
	if got := runTestWorkspaceGit(t, tree, "symbolic-ref", "--short", "HEAD"); got != branch {
		t.Fatalf("%s 当前分支为 %s，预期 %s", tree, got, branch)
	}
	if got := runTestWorkspaceGit(t, tree, "rev-parse", "HEAD"); got != commit {
		t.Fatalf("%s 当前提交为 %s，预期 %s", tree, got, commit)
	}
}

// workspaceTestMCP 只模拟 T3 项目接口，Git 过程通过真实命令执行。
type workspaceTestMCP struct {
	mu              sync.Mutex
	projects        []Project
	folders         []trackedFolder
	creates         int
	failCreate      bool
	loseCreateReply bool
}

// newWorkspaceTestClient 将工作区客户端连接到本地回环 T3 测试服务。
func newWorkspaceTestClient(t *testing.T, mcp *workspaceTestMCP) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(mcp.serveHTTP))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	t.Setenv("T3CODE_HOME", dir)
	_, port, err := loopbackOrigin(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(runtimeState{Version: 1, PID: os.Getpid(), Port: port, Origin: server.URL, StartedAt: time.Now().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	userdata := filepath.Join(dir, "userdata")
	if err := os.Mkdir(userdata, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userdata, "server-runtime.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return New(Auth{Origin: server.URL, Token: "workspace-test"})
}

// serveHTTP 返回分页项目列表，或登记项目并按场景模拟响应中断。
func (m *workspaceTestMCP) serveHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Params struct {
			Name      string
			Arguments struct {
				Cursor               int
				Title, WorkspaceRoot string
				TrackedFolders       []trackedFolder
				ProjectID            string
			}
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var result any
	switch req.Params.Name {
	case "t3_project_list":
		index := req.Params.Arguments.Cursor
		projects := []Project{}
		var next *int
		if index < len(m.projects) {
			projects = append(projects, m.projects[index])
			if index+1 < len(m.projects) {
				value := index + 1
				next = &value
			}
		}
		result = object{"projects": projects, "nextCursor": next}
	case "t3_project_read", "t3_project_update":
		for i := range m.projects {
			if m.projects[i].ID == req.Params.Arguments.ProjectID {
				if req.Params.Name == "t3_project_update" {
					m.projects[i].TrackedFolders = req.Params.Arguments.TrackedFolders
				}
				result = m.projects[i]
			}
		}
	case "t3_project_create":
		m.creates++
		if m.failCreate {
			m.failCreate = false
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		args := req.Params.Arguments
		project := Project{ID: fmt.Sprintf("project-%d", len(m.projects)+1), Title: args.Title, WorkspaceRoot: args.WorkspaceRoot, TrackedFolders: args.TrackedFolders}
		m.projects = append(m.projects, project)
		m.folders = args.TrackedFolders
		if m.loseCreateReply {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		result = project
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "id": 1, "result": object{"structuredContent": result}})
}

// TestResumeRemoteDemand 验证另一台设备已推送的需求优先于主干。
func TestResumeRemoteDemand(t *testing.T) {
	seed := initWorkspaceRepo(t, filepath.Join(t.TempDir(), "seed"), "main")
	root := t.TempDir()
	source := filepath.Join(root, "api")
	runTestWorkspaceGit(t, root, "clone", seed, source)
	branch := "feat/tut-123-orders"
	runTestWorkspaceGit(t, seed, "switch", "-c", branch)
	runTestWorkspaceGit(t, seed, "commit", "--allow-empty", "-m", "orders")
	want := runTestWorkspaceGit(t, seed, "rev-parse", "HEAD")
	runTestWorkspaceGit(t, seed, "switch", "main")
	// 本地没有该需求分支，首次挂载必须保留远端已完成的工作。
	client := newWorkspaceTestClient(t, &workspaceTestMCP{})
	w := Workspace{Name: "tut-123-orders", Branch: branch, Repositories: []string{"api"}}
	result, err := client.PrepareWorkspace(context.Background(), root, t.TempDir(), w)
	if err != nil {
		t.Fatal(err)
	}
	assertWorkspaceCheckout(t, filepath.Join(result.Root, "api"), branch, want)
}
