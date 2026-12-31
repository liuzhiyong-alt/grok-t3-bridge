package t3

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Workspace 描述一项需求。Repositories 是 codeRoot 下的相对路径，Base 可指定新分支的起点。
// PrepareWorkspace 填充 Root 和 ProjectID，并在调用方传入已绑定值时核对它们。
type Workspace struct {
	Name, Root, ProjectID, Branch string
	Repositories                  []string
	Base                          string
}

// WorkspaceCheckout 保存一次准备时回读的工作树状态，不包含改动文件名。
type WorkspaceCheckout struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Dirty  bool   `json:"dirty"`
	Reused bool   `json:"reused"`
}

// WorkspacePreparation 返回已核实的工作树，部分失败时也保留成功项。
type WorkspacePreparation struct {
	Workspace
	Checkouts []WorkspaceCheckout
}

// workspaceRepo 保存已解析的源仓库与目标路径，以及 Git 确认的复用状态。
type workspaceRepo struct {
	source, target, common string
	reuse                  bool
}

var workspacePreparations = struct {
	sync.Mutex
	active map[string]chan struct{}
}{active: make(map[string]chan struct{})}

// PrepareWorkspace 准备并回读各仓工作树，再登记需求父目录，失败后可按原参数重试。
func (c *Client) PrepareWorkspace(ctx context.Context, codeRoot, workRoot string, w Workspace) (WorkspacePreparation, error) {
	if err := validateWorkspace(w); err != nil {
		return WorkspacePreparation{}, err
	}
	if !filepath.IsAbs(codeRoot) || !filepath.IsAbs(workRoot) {
		return WorkspacePreparation{}, errors.New("请指定源仓库和工作区的绝对根路径")
	}
	codeRoot, err := filepath.EvalSymlinks(codeRoot)
	if err != nil {
		return WorkspacePreparation{}, err
	}
	if branch, err := workspaceGit(ctx, codeRoot, "check-ref-format", "--branch", w.Branch); err != nil || branch != w.Branch {
		return WorkspacePreparation{}, fmt.Errorf("无效的工作区分支 %q", w.Branch)
	}
	if err := os.MkdirAll(workRoot, 0755); err != nil {
		return WorkspacePreparation{}, err
	}
	workRoot, err = filepath.EvalSymlinks(workRoot)
	if err != nil {
		return WorkspacePreparation{}, err
	}
	root := filepath.Join(workRoot, w.Name)
	if w.Root != "" && !sameProjectPath(w.Root, root) {
		return WorkspacePreparation{}, fmt.Errorf("需求根目录与已绑定路径不一致 %q", w.Root)
	}
	w.Root = root

	release, err := lockWorkspace(ctx, "workspace:"+root)
	if err != nil {
		return WorkspacePreparation{}, err
	}
	defer release()
	if err := checkWorkspaceParents(root); err != nil {
		return WorkspacePreparation{}, err
	}
	repos, err := inspectWorkspace(ctx, codeRoot, w)
	if err != nil {
		return WorkspacePreparation{}, err
	}
	project, err := c.FindProject(ctx, root)
	if err != nil && !errors.Is(err, ErrProjectNotFound) {
		return WorkspacePreparation{}, err
	}
	if w.ProjectID != "" && project.ID != w.ProjectID {
		return WorkspacePreparation{}, fmt.Errorf("需求目录 %q 的 T3 项目与已绑定项目 %q 不一致", root, w.ProjectID)
	}
	if project.ID == "" {
		// 首次登记仅接管空目录，或能由 Git 核实的上次准备结果。
		if err := checkUnregisteredWorkspace(root, repos); err != nil {
			return WorkspacePreparation{}, err
		}
	}
	prepared := WorkspacePreparation{Workspace: w}
	for _, repo := range repos {
		checkout, err := prepareWorkspaceWorktree(ctx, repo, w.Branch, w.Base)
		if err != nil {
			return prepared, err
		}
		prepared.Checkouts = append(prepared.Checkouts, checkout)
	}
	if project.ID == "" {
		project, err = c.registerWorkspace(ctx, w, repos)
		if err != nil {
			return prepared, fmt.Errorf("工作树已准备，T3 尚未确认登记: %w", err)
		}
	}
	// T3 自动发现会略过 linked worktree，补仓时显式追加，保留用户的其他目录。
	if len(missingFolders(project, w, repos)) > 0 {
		if err := c.syncWorkspaceFolders(ctx, project, w, repos); err != nil {
			return prepared, fmt.Errorf("工作树已准备，T3 尚未确认全部子仓: %w", err)
		}
	}
	prepared.ProjectID = project.ID
	return prepared, nil
}

// syncWorkspaceFolders 在 Git 操作完成后重新读取项目，MCP 的 trackedFolders 会整体替换手动目录。
func (c *Client) syncWorkspaceFolders(ctx context.Context, project Project, w Workspace, repos []workspaceRepo) error {
	var current Project
	if err := c.tool(ctx, "t3_project_read", object{"projectId": project.ID}, &current); err != nil {
		return err
	}
	if current.ID != project.ID || !sameProjectPath(current.WorkspaceRoot, w.Root) {
		return errors.New("需求所属项目已变化")
	}
	missing := missingFolders(current, w, repos)
	if len(missing) == 0 {
		return nil
	}
	var folders []trackedFolder
	for _, f := range current.TrackedFolders {
		if !f.Discovered {
			folders = append(folders, f)
		}
	}
	var updated Project
	if err := c.tool(ctx, "t3_project_update", object{"projectId": project.ID, "trackedFolders": append(folders, missing...)}, &updated); err != nil {
		return err
	}
	if updated.ID != project.ID || !sameProjectPath(updated.WorkspaceRoot, w.Root) || len(missingFolders(updated, w, repos)) > 0 {
		return errors.New("T3 尚未确认需求中的全部工作树，请重试")
	}
	return nil
}

// validateWorkspace 拒绝越界、Git 元数据和相互重叠的工作树路径。
func validateWorkspace(w Workspace) error {
	if !filepath.IsLocal(w.Name) || filepath.Base(w.Name) != w.Name ||
		w.Name == "." || strings.ContainsAny(w.Name, `/\`) || !validWorkspaceComponent(w.Name) {
		return fmt.Errorf("无效的需求目录名 %q", w.Name)
	}
	if w.Branch == "" || len(w.Repositories) == 0 {
		return errors.New("请指定工作区分支和源仓库")
	}
	seen := make(map[string]struct{}, len(w.Repositories))
	for _, name := range w.Repositories {
		if !filepath.IsLocal(name) || name == "." || name != filepath.Clean(name) {
			return fmt.Errorf("无效的源仓库相对路径 %q", name)
		}
		for part := name; part != "."; part = filepath.Dir(part) {
			if !validWorkspaceComponent(filepath.Base(part)) {
				return fmt.Errorf("源仓库路径 %q 包含无效目录名", name)
			}
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("源仓库路径重复 %q", name)
		}
		seen[name] = struct{}{}
	}
	for name := range seen {
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			if _, exists := seen[parent]; exists {
				return fmt.Errorf("源仓库路径 %q 和 %q 相互重叠", name, parent)
			}
		}
	}
	return nil
}

// validWorkspaceComponent 拒绝 Git 元数据名和 Windows 会折叠的目录别名。
func validWorkspaceComponent(name string) bool {
	return !strings.EqualFold(name, ".git") && (runtime.GOOS != "windows" || name == strings.TrimRight(name, " ."))
}

// lockWorkspace 只序列化同一路径的准备过程，等待者可以响应取消。
func lockWorkspace(ctx context.Context, root string) (func(), error) {
	key := strings.ToLower(root)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		workspacePreparations.Lock()
		done := workspacePreparations.active[key]
		if done == nil {
			done = make(chan struct{})
			workspacePreparations.active[key] = done
			workspacePreparations.Unlock()
			return func() {
				workspacePreparations.Lock()
				delete(workspacePreparations.active, key)
				close(done)
				workspacePreparations.Unlock()
			}, nil
		}
		workspacePreparations.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// checkWorkspaceParents 确认需求目录与中间目录是普通目录，避免沿符号链接写入或嵌套 Git 工作树。
func checkWorkspaceParents(dir string) error {
	for current := dir; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		switch {
		case err == nil && !info.IsDir():
			return fmt.Errorf("工作区父路径 %q 已被占用", current)
		case err == nil:
			if _, err := os.Lstat(filepath.Join(current, ".git")); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("工作区父路径 %q 包含 Git 元数据或无法核对", current)
			}
		case !errors.Is(err, os.ErrNotExist):
			return err
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

// checkUnregisteredWorkspace 检查未登记目录，只接受已核实的工作树及其路径所需的普通目录。
func checkUnregisteredWorkspace(root string, repos []workspaceRepo) error {
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	allowed := make(map[string]bool)
	for _, repo := range repos {
		if repo.reuse {
			allowed[repo.target] = true
		}
		for dir := filepath.Dir(repo.target); dir != root; dir = filepath.Dir(dir) {
			allowed[dir] = false
		}
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		if worktree, ok := allowed[path]; ok && entry.IsDir() {
			if worktree {
				return filepath.SkipDir
			}
			return nil
		}
		return fmt.Errorf("未登记的需求目录包含其他内容 %q", path)
	})
}

// registerWorkspace 用现有父目录登记 T3 项目，并在写入结果未知时按路径查证一次。
func (c *Client) registerWorkspace(ctx context.Context, w Workspace, repos []workspaceRepo) (Project, error) {
	folders := missingFolders(Project{}, w, repos)
	var project Project
	err := c.tool(ctx, "t3_project_create", object{
		"title": w.Name, "workspaceRoot": w.Root, "trackedFolders": folders,
	}, &project)
	if err == nil && project.ID != "" && project.ArchivedAt == "" && project.DeletedAt == "" &&
		sameProjectPath(project.WorkspaceRoot, w.Root) {
		return project, nil
	}
	if err == nil {
		err = errors.New("T3 返回的项目未指向需求根目录")
	}
	// 登记成功但回执中断时，查证已存在的项目即可恢复。
	found, lookupErr := c.FindProject(ctx, w.Root)
	if lookupErr == nil {
		return found, nil
	}
	return Project{}, fmt.Errorf("登记 T3 工作区 %q: %w", w.Root, err)
}

// missingFolders 只补本次需要、且 T3 尚未跟踪的工作树。
func missingFolders(project Project, w Workspace, repos []workspaceRepo) []trackedFolder {
	var missing []trackedFolder
	for i, repo := range repos {
		found := false
		for _, f := range project.TrackedFolders {
			if sameProjectPath(f.Path, repo.target) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, trackedFolder{Name: w.Repositories[i], Path: repo.target})
		}
	}
	return missing
}
