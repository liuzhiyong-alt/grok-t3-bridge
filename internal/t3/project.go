package t3

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type Project struct {
	ID, Title, WorkspaceRoot, ArchivedAt, DeletedAt string
	TrackedFolders                                  []trackedFolder
}

// trackedFolder 区分手动登记和 T3 自动发现的目录。
type trackedFolder struct {
	Discovered bool   `json:"discovered,omitempty"`
	Name       string `json:"name"`
	Path       string `json:"path"`
}
type Target struct {
	ID, Root, Base string
	Remote         bool
}

// ErrProjectNotFound 表示 T3 没有为该路径登记活动项目。
var ErrProjectNotFound = errors.New("请先在本机 T3 中打开该项目")

// ResolveProject 保留旧调用者的 Git 仓库目标和基线解析，并按路径查找 T3 项目。
func (c *Client) ResolveProject(ctx context.Context, root string) (Target, error) {
	var result Target
	path, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(path) {
		return result, errors.New("请选择项目根目录")
	}
	actual, err := workspaceGit(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil || !sameProjectPath(actual, path) {
		return result, errors.New("请选择 Git 仓库根目录")
	}
	remote, err := workspaceGit(ctx, path, "remote")
	if err != nil {
		return result, err
	}
	result.Remote = remote != ""
	if result.Remote {
		if _, err := workspaceGit(ctx, path, "remote", "get-url", "origin"); err != nil {
			return Target{}, errors.New("无法确定 origin 远端")
		}
		result.Base, err = workspaceGit(ctx, path, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		if err != nil || !strings.HasPrefix(result.Base, "origin/") {
			return Target{}, errors.New("无法确定远程默认分支，请先核对 origin/HEAD")
		}
	} else {
		result.Base = localWorkspaceBase(ctx, path)
		if result.Base == "" {
			return Target{}, errors.New("无法确定本地主干")
		}
	}
	project, err := c.FindProject(ctx, path)
	if err != nil {
		return Target{}, err
	}
	result.Root, result.ID = path, project.ID
	return result, nil
}

// FindProject 按本机绝对路径查找唯一的活动 T3 项目，支持普通目录和 Git 仓库目录。
func (c *Client) FindProject(ctx context.Context, root string) (Project, error) {
	if !filepath.IsAbs(root) {
		return Project{}, errors.New("请指定项目的绝对路径")
	}
	var match Project
	cursor := 0
	// 扫描完整列表，避免同一路径在后续页还有活动记录。
	for {
		var page struct {
			Projects   []Project
			NextCursor *int
		}
		if err := c.tool(ctx, "t3_project_list", object{"limit": 100, "cursor": cursor}, &page); err != nil {
			return Project{}, err
		}
		if page.Projects == nil {
			return Project{}, errors.New("T3 返回的项目列表无效")
		}
		for _, p := range page.Projects {
			if p.ArchivedAt != "" || p.DeletedAt != "" || !sameProjectPath(p.WorkspaceRoot, root) {
				continue
			}
			if p.ID == "" || match.ID != "" {
				return Project{}, errors.New("T3 返回了无效或重复的项目记录")
			}
			match = p
		}
		if page.NextCursor == nil {
			break
		}
		if *page.NextCursor <= cursor {
			return Project{}, errors.New("T3 项目列表的分页游标无效")
		}
		cursor = *page.NextCursor
	}
	if match.ID == "" {
		return Project{}, ErrProjectNotFound
	}
	return match, nil
}

// sameProjectPath 比较本机路径，识别指向同一现存目录的路径别名。
func sameProjectPath(a, b string) bool {
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	left, errA := os.Stat(a)
	right, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(left, right)
}
