package t3

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// inspectWorkspace 核对所有源仓库和目标的归属，再允许创建缺少的工作树。
func inspectWorkspace(ctx context.Context, codeRoot string, w Workspace) ([]workspaceRepo, error) {
	repos := make([]workspaceRepo, 0, len(w.Repositories))
	seen := make(map[string]string, len(w.Repositories))
	for _, name := range w.Repositories {
		source, err := filepath.EvalSymlinks(filepath.Join(codeRoot, name))
		if err != nil {
			return nil, fmt.Errorf("解析源仓库 %q: %w", name, err)
		}
		if rel, err := filepath.Rel(codeRoot, source); err != nil || !filepath.IsLocal(rel) || rel == "." {
			return nil, fmt.Errorf("源仓库 %q 指向源根目录之外", name)
		}
		top, err := workspaceGit(ctx, source, "rev-parse", "--show-toplevel")
		if err != nil || !sameProjectPath(top, source) {
			return nil, fmt.Errorf("源目录 %q 不是 Git 仓库根目录", source)
		}
		common, err := workspaceGit(ctx, source, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return nil, fmt.Errorf("读取源仓库 %q 的 Git 目录: %w", name, err)
		}
		if other, ok := seen[common]; ok {
			return nil, fmt.Errorf("源仓库 %q 和 %q 指向同一 Git 仓库", name, other)
		}
		seen[common] = name

		repo := workspaceRepo{source: source, target: filepath.Join(w.Root, name), common: common}
		if err := checkWorkspaceParents(filepath.Dir(repo.target)); err != nil {
			return nil, err
		}
		repo.reuse, err = findWorkspaceWorktree(ctx, repo, w.Branch)
		if err != nil {
			return nil, err
		}
		repos = append(repos, repo)
	}
	return repos, nil
}

// findWorkspaceWorktree 只复用 Git 已登记、仓库身份和分支都匹配的目标路径。
func findWorkspaceWorktree(ctx context.Context, repo workspaceRepo, branch string) (bool, error) {
	out, err := workspaceGit(ctx, repo.source, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, fmt.Errorf("读取 %q 的 Git 工作树: %w", repo.source, err)
	}
	var path, ref string
	var found bool
	for _, item := range strings.Split(out, "\x00") {
		if value, ok := strings.CutPrefix(item, "worktree "); ok {
			path = value
		}
		if value, ok := strings.CutPrefix(item, "branch "); ok {
			ref = value
		}
		if item != "" || path == "" {
			continue
		}
		if sameProjectPath(path, repo.target) {
			info, statErr := os.Lstat(repo.target)
			actual, gitErr := workspaceGit(ctx, repo.target, "rev-parse", "--path-format=absolute", "--git-common-dir")
			gitDir, dirErr := workspaceGit(ctx, repo.target, "rev-parse", "--absolute-git-dir")
			if statErr != nil || !info.IsDir() || dirErr != nil || sameProjectPath(gitDir, repo.common) ||
				gitErr != nil || !sameProjectPath(actual, repo.common) || ref != "refs/heads/"+branch {
				return false, fmt.Errorf("工作树路径 %q 的 Git 状态或分支与需求不一致", repo.target)
			}
			found = true
		} else if ref == "refs/heads/"+branch {
			return false, fmt.Errorf("分支 %q 已被工作树 %q 占用", branch, path)
		}
		path, ref = "", ""
	}
	if found {
		return true, nil
	}
	if _, err := os.Lstat(repo.target); !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("工作树路径 %q 已被占用或无法核对", repo.target)
	}
	return false, nil
}

// prepareWorkspaceWorktree 在同一仓库锁内核对归属、准备工作树并回读状态。
func prepareWorkspaceWorktree(ctx context.Context, repo workspaceRepo, branch, base string) (WorkspaceCheckout, error) {
	release, err := lockWorkspace(ctx, "git:"+repo.common)
	if err != nil {
		return WorkspaceCheckout{}, err
	}
	defer release()
	reuse, err := findWorkspaceWorktree(ctx, repo, branch)
	if err != nil {
		return WorkspaceCheckout{}, err
	}
	if !reuse {
		if err := addWorkspaceWorktree(ctx, repo, branch, base); err != nil {
			return WorkspaceCheckout{}, err
		}
	}
	return readWorkspaceCheckout(ctx, repo.target, branch, reuse)
}

// readWorkspaceCheckout 使用 Git 的机器可读格式核对实际分支、提交和在途改动。
func readWorkspaceCheckout(ctx context.Context, path, branch string, reused bool) (WorkspaceCheckout, error) {
	// 一次读取取得分支和改动状态，且不刷新用户工作树的索引。
	out, err := workspaceGit(ctx, path, "--no-optional-locks", "status", "--porcelain=v2", "--branch", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return WorkspaceCheckout{}, fmt.Errorf("读取工作树 %q 的状态: %w", path, err)
	}
	checkout := WorkspaceCheckout{Path: path, Reused: reused}
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "# branch.oid "):
			checkout.Head = strings.TrimPrefix(line, "# branch.oid ")
		case strings.HasPrefix(line, "# branch.head "):
			checkout.Branch = strings.TrimPrefix(line, "# branch.head ")
		case line != "" && !strings.HasPrefix(line, "# "):
			checkout.Dirty = true
		}
	}
	if checkout.Branch != branch || checkout.Head == "" || checkout.Head == "(initial)" {
		return WorkspaceCheckout{}, fmt.Errorf("工作树 %q 的分支或提交与准备结果不一致", path)
	}
	return checkout, nil
}

// addWorkspaceWorktree 将现有需求分支挂到目标，或从核对后的基线新建同名分支。
func addWorkspaceWorktree(ctx context.Context, repo workspaceRepo, branch, base string) error {
	args := []string{"worktree", "add", "--no-guess-remote"}
	_, err := workspaceGit(ctx, repo.source, "show-ref", "--quiet", "--verify", "refs/heads/"+branch)
	if err != nil {
		var exited *exec.ExitError
		if !errors.As(err, &exited) || exited.ExitCode() != 1 {
			return fmt.Errorf("核对仓库 %q 的分支 %q: %w", repo.source, branch, err)
		}
		commit, err := workspaceBaseCommit(ctx, repo.source, base, branch)
		if err != nil {
			return fmt.Errorf("确定仓库 %q 的基线: %w", repo.source, err)
		}
		args = append(args, "--no-track", "-b", branch, "--", repo.target, commit)
	} else {
		// 保留已有分支提交。Git 会拒绝正在其他工作树检出的分支。
		args = append(args, "--", repo.target, branch)
	}
	if err := checkWorkspaceParents(filepath.Dir(repo.target)); err != nil {
		return err
	}
	if _, err := os.Lstat(repo.target); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("工作树路径 %q 已被占用或无法核对", repo.target)
	}
	if _, err := workspaceGit(ctx, repo.source, args...); err != nil {
		return fmt.Errorf("创建分支 %q 的工作树 %q: %w", branch, repo.target, err)
	}
	return nil
}

// workspaceBaseCommit 解析新分支的起点，无显式基线时优先续接远端需求分支。
func workspaceBaseCommit(ctx context.Context, repo, base, demand string) (string, error) {
	remoteOutput, err := workspaceGit(ctx, repo, "remote")
	if err != nil {
		return "", err
	}
	remotes := strings.Fields(remoteOutput)
	remote := ""
	for _, name := range remotes {
		if explicit, ok := strings.CutPrefix(strings.TrimPrefix(base, "refs/remotes/"), name+"/"); ok {
			if _, err := workspaceGit(ctx, repo, "fetch", "--no-tags", "--no-write-fetch-head", "--", name); err != nil {
				return "", fmt.Errorf("更新远端 %q: %w", name, err)
			}
			return workspaceCommit(ctx, repo, "refs/remotes/"+name+"/"+explicit)
		}
		if name == "origin" || len(remotes) == 1 {
			remote = name
		}
	}
	if base != "" {
		if commit, err := workspaceCommit(ctx, repo, base); err == nil {
			return commit, nil
		}
		if remote != "" {
			if _, err := workspaceGit(ctx, repo, "fetch", "--no-tags", "--no-write-fetch-head", "--", remote); err != nil {
				return "", fmt.Errorf("更新远端 %q: %w", remote, err)
			}
			if commit, err := workspaceCommit(ctx, repo, "refs/remotes/"+remote+"/"+base); err == nil {
				return commit, nil
			}
		}
		return "", fmt.Errorf("找不到指定的 Git 基线 %q", base)
	}
	if remote != "" {
		return remoteWorkspaceBase(ctx, repo, remote, demand)
	}
	if len(remotes) != 0 {
		return "", errors.New("存在多个远端且没有 origin，请指定 Git 基线")
	}
	if base := localWorkspaceBase(ctx, repo); base != "" {
		return workspaceCommit(ctx, repo, "refs/heads/"+base)
	}
	return "", errors.New("无法确定本地主干，请指定 Git 基线")
}

// remoteWorkspaceBase 优先续接跨设备推送的需求，只有远端无此分支时才从最新主干开始。
func remoteWorkspaceBase(ctx context.Context, repo, remote, demand string) (string, error) {
	wanted := "refs/heads/" + demand
	out, err := workspaceGit(ctx, repo, "ls-remote", "--symref", "--", remote, "HEAD", wanted)
	if err != nil {
		return "", fmt.Errorf("读取远端 %q 的需求分支与主干: %w", remote, err)
	}
	// 只接受完整引用相等的分支，避免 Git 后缀匹配选错基线。
	var ref string
	for _, line := range strings.Split(out, "\n") {
		left, right, _ := strings.Cut(line, "\t")
		if right == wanted {
			ref = wanted
			break
		}
		if right == "HEAD" && strings.HasPrefix(left, "ref: refs/heads/") {
			ref = strings.TrimPrefix(left, "ref: ")
		}
	}
	if ref == "" {
		return "", fmt.Errorf("无法确定远端 %q 的默认分支，请指定 Git 基线", remote)
	}
	// 单独更新远程跟踪引用，不覆盖共享 FETCH_HEAD。
	tracking := "refs/remotes/" + remote + "/" + strings.TrimPrefix(ref, "refs/heads/")
	if _, err := workspaceGit(ctx, repo, "fetch", "--no-tags", "--no-write-fetch-head", "--", remote, "+"+ref+":"+tracking); err != nil {
		return "", fmt.Errorf("更新远端引用 %q: %w", ref, err)
	}
	return workspaceCommit(ctx, repo, tracking)
}

// localWorkspaceBase 按旧入口的约定查找无远端仓库的本地主干。
func localWorkspaceBase(ctx context.Context, repo string) string {
	for _, name := range []string{"main", "master"} {
		if _, err := workspaceCommit(ctx, repo, "refs/heads/"+name); err == nil {
			return name
		}
	}
	return ""
}

// workspaceCommit 仅接受能解析为提交的基线，并将输入作为 Git 数据传入。
func workspaceCommit(ctx context.Context, repo, ref string) (string, error) {
	return workspaceGit(ctx, repo, "rev-parse", "--quiet", "--verify", "--end-of-options", ref+"^{commit}")
}

// workspaceGit 在指定目录运行 Git，隔离可将操作重定向到其他仓库的环境变量。
func workspaceGit(ctx context.Context, dir string, args ...string) (string, error) {
	bin := "/usr/bin/git"
	if runtime.GOOS == "windows" {
		bin = "git.exe"
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"-C", dir}, args...)...)
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_NAMESPACE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH":
			return true
		}
		return false
	})
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return strings.TrimSuffix(string(out), "\n"), err
}
