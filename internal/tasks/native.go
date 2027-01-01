package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

var (
	errNativeQueued  = errors.New("T3 已排队，跟踪待确认")
	errNativePending = errors.New("T3 已提交，跟踪待确认")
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
		// 原生回执仍可供调用方查看。仅在本机报告跟踪诊断，避免调用方重发。
		issue := err.Error()
		if err != errNativeQueued && err != errNativePending {
			issue = "T3 已提交，通知登记失败：" + issue
		}
		e.mu.Lock()
		if e.client == client {
			e.issue = issue
		}
		e.mu.Unlock()
	}
	return result, nil
}

// observe 从结构化结果或文本 JSON 中读取 T3 实际分配的会话和轮次。
func (e *Engine) observe(params, result json.RawMessage) error {
	var call struct {
		Name      string
		Arguments struct {
			Title, EnvironmentID, ThreadID, ProjectID, Message string
			Attachments                                        []json.RawMessage
			Scratch                                            bool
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
	if (len(raw) == 0 || bytes.Equal(raw, []byte("null"))) && len(response.Content) > 0 {
		raw = []byte(response.Content[0].Text)
	}
	var receipt struct {
		t3.Binding
		Delivery, Status string
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return err
	}
	b := receipt.Binding
	if b.RunID == "" {
		// 排队的消息 ID 只证明受理，不能用它或当前轮次代替新轮次。
		if receipt.Delivery == "queued" || receipt.Status == "queued" {
			return errNativeQueued
		}
		if call.Name == "t3_thread_launch" && b.ThreadID != "" && (receipt.Status == "" || receipt.Status == "idle") && receipt.Delivery == "" &&
			strings.TrimSpace(call.Arguments.Message) == "" && len(call.Arguments.Attachments) == 0 {
			return nil
		}
		return errNativePending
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
	return e.registerRun(b, in.Title, registration{manual: true, watch: in.RunID == "", single: in.RunID != ""})
}

// track 在同一个事务内核对已有轮次，重试、运行中补充和手动跟踪共用记录。
func (e *Engine) track(b t3.Binding, title string) (View, error) {
	return e.registerRun(b, title, registration{manual: true, watch: true})
}

// registration 区分主动关注、原生启动、单轮补查和事件驱动的续接。
type registration struct {
	scratch, launch, watch, single, manual bool
	afterKey                               string
	historyGap                             bool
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
		var pendingSingle bool
		for _, item := range store.All[Job](t, "operations") {
			if item.State == "steered" || item.Binding.ThreadID != b.ThreadID {
				continue
			}
			if b.EnvironmentID != "" && item.Binding.EnvironmentID != "" && item.Binding.EnvironmentID != b.EnvironmentID {
				continue
			}
			if item.Binding.RunID == b.RunID || item.ResultRun == b.RunID {
				if item.SingleRun && opt.afterKey != "" {
					advanceSingleRun(t, opt.afterKey, &item, opt.historyGap)
				}
				if opt.watch {
					t.Put("following", item.Ref, follow{Ref: item.Ref})
				}
				v = visible(t, item, c)
				return nil
			}
			if !item.SingleRun {
				previous = item
			} else if item.awaitingResult() {
				pendingSingle = true
			}
		}
		if opt.afterKey != "" && !canAdvanceFollow(t, previous, opt.afterKey, b.RunID, opt.historyGap && pendingSingle) {
			return nil
		}
		// 补查某个指定轮次不应挤掉正在跟进的最新执行。
		j := newJob(c, title)
		// 首次登记决定来源。对同一轮次的回执重试或手工补查复用已有记录。
		switch {
		case opt.afterKey != "":
			j.Source, j.HistoryGap = "observed", opt.historyGap
		case opt.manual:
			j.Source = "manual"
		}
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
		j.HistoryGap = original.HistoryGap
		j.Allowed = j.Allowed && original.Allowed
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
