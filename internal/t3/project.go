package t3

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type Project struct{ ID, Title, WorkspaceRoot, ArchivedAt, DeletedAt string }
type Target struct {
	ID, Root, Base string
	Remote         bool
}

// ResolveProject 只对用户主动选择的本机个人仓库查找精确匹配的 T3 项目。
// 无法在 T3 执行端落实只读限制，因此不会把受监督模式当成只读权限。
func (c *Client) ResolveProject(ctx context.Context, root string) (Target, error) {
	var result Target
	path, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(path) || strings.Contains(strings.ToLower(path), "tv-zone") {
		return result, errors.New("请选择个人项目根目录")
	}
	bin := "/usr/bin/git"
	if runtime.GOOS == "windows" {
		bin = "git.exe"
	}
	git := func(args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, bin, append([]string{"-C", path}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	actual, err := git("rev-parse", "--show-toplevel")
	if err != nil || filepath.Clean(actual) != path {
		return result, errors.New("请选择 Git 仓库根目录")
	}
	remote, err := git("remote")
	if err != nil {
		return result, err
	}
	result.Remote = remote != ""
	if result.Remote {
		address, err := git("remote", "get-url", "origin")
		if err != nil || strings.Contains(strings.ToLower(address), "tv-zone") {
			return Target{}, errors.New("仅支持个人 origin 仓库")
		}
		result.Base, err = git("symbolic-ref", "--short", "refs/remotes/origin/HEAD")
		if err != nil || !strings.HasPrefix(result.Base, "origin/") {
			return Target{}, errors.New("无法确定远程默认分支，请先核对 origin/HEAD")
		}
	} else {
		for _, name := range []string{"main", "master"} {
			if _, err := git("show-ref", "--verify", "refs/heads/"+name); err == nil {
				result.Base = name
				break
			}
		}
		if result.Base == "" {
			return Target{}, errors.New("无法确定本地主干")
		}
	}
	// 项目列表不离开进程，不把其他项目交给 Grok。
	cursor := 0
	for range 50 {
		var page struct {
			Projects   []Project
			NextCursor *int
		}
		if err := c.tool(ctx, "t3_project_list", object{"limit": 100, "cursor": cursor}, &page); err != nil {
			return Target{}, err
		}
		for _, p := range page.Projects {
			if p.ArchivedAt != "" || p.DeletedAt != "" || filepath.Clean(p.WorkspaceRoot) != path {
				continue
			}
			if result.ID != "" {
				return Target{}, errors.New("同一路径存在多个项目")
			}
			result.Root = path
			result.ID = p.ID
		}
		if page.NextCursor == nil && result.ID != "" {
			return result, nil
		}
		if page.NextCursor == nil || *page.NextCursor <= cursor {
			break
		}
		cursor = *page.NextCursor
	}
	return Target{}, errors.New("请先在本机 T3 中打开该项目")
}
