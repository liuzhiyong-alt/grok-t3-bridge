package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// Native 保留上游响应。只有产生执行轮次的操作才登记通知。
func (e *Engine) Native(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	e.mu.Lock()
	e.lastCall = time.Now().Unix()
	client := e.client
	e.mu.Unlock()
	if client == nil {
		return nil, errors.New("请先连接 T3")
	}
	result, err := client.Native(ctx, method, params)
	if err != nil || method != "tools/call" {
		return result, err
	}
	if err = e.observe(params, result); err != nil {
		// 原生写入已成功，记录故障供诊断，避免调用方重发同一条消息。
		e.mu.Lock()
		e.issue = "T3 已执行，通知登记失败：" + err.Error()
		e.mu.Unlock()
	}
	return result, nil
}

// observe 从结构化结果或文本 JSON 中读取 T3 实际分配的会话和轮次。
func (e *Engine) observe(params, result json.RawMessage) error {
	var call struct {
		Name      string
		Arguments struct {
			Title, EnvironmentID, ThreadID, ProjectID string
			Scratch                                   bool
		}
	}
	if json.Unmarshal(params, &call) != nil {
		return nil
	}
	switch call.Name {
	case "t3_thread_launch", "t3_thread_send", "t3_thread_send_attachments", "t3_project_delete":
	default:
		return nil
	}
	var response struct {
		IsError           bool
		StructuredContent json.RawMessage
		Content           []struct{ Text string }
	}
	if err := json.Unmarshal(result, &response); err != nil {
		return err
	}
	if response.IsError {
		return nil
	}
	if call.Name == "t3_project_delete" {
		// 工作区只在本机创建。删除项目后保留任务历史和磁盘目录，释放需求名。
		if call.Arguments.EnvironmentID != "" || call.Arguments.ProjectID == "" {
			return nil
		}
		return e.DB.Update(func(t *store.Tx) error {
			if w := workspaceForProject(t, call.Arguments.ProjectID); w.Name != "" {
				t.Delete("workspaces", w.Name)
			}
			return nil
		})
	}
	raw := response.StructuredContent
	if len(raw) == 0 && len(response.Content) > 0 {
		raw = []byte(response.Content[0].Text)
	}
	var b t3.Binding
	if err := json.Unmarshal(raw, &b); err != nil {
		return err
	}
	// 空闲会话还没有可跟踪的执行。
	if b.RunID == "" {
		return nil
	}
	if b.ThreadID == "" {
		b.ThreadID = call.Arguments.ThreadID
	}
	if b.EnvironmentID == "" {
		b.EnvironmentID = call.Arguments.EnvironmentID
	}
	// 原生工具可能返回项目当前分支，它并不表示 Bridge 创建了独立工作树。
	b.Branch = ""
	_, err := e.registerRun(b, call.Arguments.Title, registration{scratch: call.Arguments.Scratch, launch: call.Name == "t3_thread_launch"})
	return err
}

// trackExisting 让用户把在 T3 里发起的执行加入回报列表。
func (e *Engine) trackExisting(in Input) (View, error) {
	c, ready := e.clientState()
	if !ready || in.ThreadID == "" {
		return View{}, errors.New("请连接 T3 并指定 thread_id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := c.LookupBinding(ctx, t3.Binding{ThreadID: in.ThreadID, RunID: in.RunID, EnvironmentID: in.EnvironmentID})
	if err != nil {
		return View{}, err
	}
	return e.registerRun(b, in.Title, registration{watch: in.RunID == "", single: in.RunID != ""})
}

// track 在同一个事务内核对已有轮次，重试、运行中补充和手动跟踪共用记录。
func (e *Engine) track(b t3.Binding, title string) (View, error) {
	return e.registerRun(b, title, registration{watch: true})
}

// registration 区分主动关注、原生启动、单轮补查和事件驱动的续接。
type registration struct {
	scratch, launch, watch, single bool
	afterKey                       string
}

// registerRun 合并原生回执和关注补查。自动发现的轮次必须仍接在原任务后面。
func (e *Engine) registerRun(b t3.Binding, title string, opt registration) (View, error) {
	if b.ThreadID == "" || b.RunID == "" {
		return View{}, errors.New("没有可跟踪的执行轮次")
	}
	b, err := t3.BindingScope(b)
	if err != nil {
		return View{}, err
	}
	var v View
	err = e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		var previous Job
		for _, item := range store.All[Job](t, "operations") {
			if item.State == "steered" || item.Binding.ThreadID != b.ThreadID {
				continue
			}
			if b.EnvironmentID != "" && item.Binding.EnvironmentID != "" && item.Binding.EnvironmentID != b.EnvironmentID {
				continue
			}
			if item.Binding.RunID == b.RunID || item.ResultRun == b.RunID {
				if opt.watch {
					t.Put("following", item.Ref, follow{Ref: item.Ref})
				}
				v = visible(t, item, c)
				return nil
			}
			if !item.SingleRun {
				previous = item
			}
		}
		if opt.afterKey != "" && (previous.Key != opt.afterKey || !follows(t, previous.Ref)) {
			return nil
		}
		// 补查某个指定轮次不应挤掉正在跟进的最新执行。
		j := newJob(c, title)
		j.SingleRun = opt.single && previous.Key != ""
		scratch := opt.scratch
		if previous.Ref != "" {
			if current, ok := latest(t, previous.Ref); ok && current.Key == previous.Key && !j.SingleRun {
				j.Ref, j.Revision = previous.Ref, previous.Revision+1
			} else if opt.afterKey != "" {
				return nil
			}
			scratch = scratch || previous.Scratch
			if j.Title == "" {
				j.Title = previous.Title
			}
			if b.ProjectID == "" {
				b.ProjectID = previous.Project
			}
			if b.EnvironmentID == "" {
				b.EnvironmentID = previous.Binding.EnvironmentID
			}
			if b.Link == "" {
				b.Link = previous.Binding.Link
			}
		}
		if j.Title == "" {
			j.Title = "T3 会话"
		}
		j.State, j.Binding, j.Project, j.Model = "running", b, b.ProjectID, b.ModelSelection
		j.Scratch = scratch
		if scratch {
			j.Project = ""
		}
		j.Workspace = workspaceForProject(t, j.Project)
		t.Put("operations", j.Key, j)
		t.Put("tasks", j.Ref, j.Key)
		if opt.watch || opt.launch {
			t.Put("following", j.Ref, follow{Ref: j.Ref})
		}
		v = visible(t, j, c)
		return nil
	})
	// 立即核对，覆盖先收到结束事件、后拿到启动回执的情况。
	e.signal()
	return v, err
}

// mergeSteer 把同轮补充转交新版本核对，避免二次通知。
func mergeSteer(t *store.Tx, j *Job, b t3.Binding) {
	for _, original := range store.All[Job](t, "operations") {
		if original.Ref != j.Ref || original.Revision+1 != j.Revision {
			continue
		}
		// 已返回给 Grok 的新版本号继续有效。旧记录作为历史，后续只核对新版本。
		j.Binding = b
		j.State = original.State
		j.Summary, j.ResultRun = original.Summary, original.ResultRun
		j.Next = 0
		if original.State == "running" || original.State == "waiting" {
			withdraw(t, original)
			original.State = "steered"
			t.Put("operations", original.Key, original)
		}
		t.Put("operations", j.Key, *j)
		return
	}
}
