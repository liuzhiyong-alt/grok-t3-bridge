package tasks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// workspaceForProject 将原生调用的 T3 项目关联到已准备的需求。
func workspaceForProject(t *store.Tx, id string) t3.Workspace {
	if id != "" {
		for _, w := range store.All[t3.Workspace](t, "workspaces") {
			if w.ProjectID == id {
				return w
			}
		}
	}
	return t3.Workspace{}
}

// prepare 在独立阶段准备工作区。重启可以继续核实目录，此时还没有发起执行。
func (e *Engine) prepare(ctx context.Context, c *t3.Client, j Job) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var cfg Config
	var prepared t3.WorkspacePreparation
	w := j.Workspace
	// 按项目 ID 续接时没有显式基线，旧版已入队的任务可能带有历史值。
	if w.ProjectID != "" {
		w.Base = ""
	}
	err := e.DB.Update(func(t *store.Tx) error {
		cfg = config(t)
		var saved t3.Workspace
		if t.Get("workspaces", w.Name, &saved) {
			if w.Branch != "" && w.Branch != saved.Branch {
				return errors.New("需求已有分支 " + saved.Branch)
			}
			for _, repo := range w.Repositories {
				if !slices.Contains(saved.Repositories, repo) {
					saved.Repositories = append(saved.Repositories, repo)
				}
			}
			// 基线只用于本次新建的分支。省略时由 Git 重新选择基线。
			saved.Base = w.Base
			w = saved
		}
		return nil
	})
	if err == nil {
		if w.Branch == "" {
			w.Branch = "feat/" + strings.Join(strings.Fields(w.Name), "-")
		}
		prepared, err = c.PrepareWorkspace(ctx, cfg.CodeRoot, cfg.WorkRoot, w)
	}
	failure := e.DB.Update(func(t *store.Tx) error {
		j.Updated = time.Now().Unix()
		// 准备回执保留已核实的本地结果，即使项目登记尚未完成。
		if j.PrepareOnly {
			j.Root, j.Checkouts = prepared.Root, prepared.Checkouts
		}
		if err != nil {
			j.State, j.Error = "failed", err.Error()
			if errors.Is(err, t3.ErrDenied) {
				j.Error += "。重新授权后用原请求号重试，可复用已建工作树。"
			}
			enqueue(t, j, "")
		} else {
			w = prepared.Workspace
			t.Put("workspaces", w.Name, w)
			j.Workspace, j.Project, j.Root = w, w.ProjectID, w.Root
			j.State = "queued"
			if j.PrepareOnly {
				j.State = "completed"
				enqueue(t, j, "")
			}
		}
		t.Put("operations", j.Key, j)
		return nil
	})
	if failure != nil {
		e.mu.Lock()
		e.issue = "工作区记录保存失败"
		e.mu.Unlock()
	}
}
