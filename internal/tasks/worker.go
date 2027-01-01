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

// signal 合并唤醒请求，真实工作由持久状态决定。
func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Connect 切换授权时取消旧流。旧连接不能更新新连接的就绪状态。
func (e *Engine) Connect(ctx context.Context, a t3.Auth) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.cancel()
	}
	e.client = nil
	e.connected = false
	e.streams = map[string]bool{}
	e.issue = "等待授权"
	if a.Token == "" {
		return
	}
	c := t3.New(a)
	e.client = c
	e.issue = "连接中"
	ctx, e.cancel = context.WithCancel(ctx)
	e.wg.Go(func() {
		for ctx.Err() == nil {
			probe, stop := context.WithTimeout(ctx, 25*time.Second)
			err := c.Probe(probe)
			stop()
			e.mu.Lock()
			if e.client != c {
				e.mu.Unlock()
				return
			}
			if err == nil {
				e.connected = true
				e.issue = ""
				e.mu.Unlock()
				break
			}
			e.issue = err.Error()
			e.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
		}
		for _, name := range t3.Events {
			e.wg.Go(func() { e.watch(ctx, c, name) })
		}
	})
}

// watch 每个连接与事件名单独维护游标。重连和截断强制核对所有在途轮次。
func (e *Engine) watch(ctx context.Context, c *t3.Client, name string) {
	key := c.ID + "|" + name
	for ctx.Err() == nil {
		var cursor string
		err := e.DB.Update(func(t *store.Tx) error { t.Get("cursors", key, &cursor); return nil })
		if err == nil {
			err = c.Stream(ctx, name, cursor, func(kind string, event t3.Event) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := e.record(key, kind, event); err != nil {
					return err
				}
				e.mu.Lock()
				if c == e.client {
					e.beats[name] = time.Now().Unix()
				}
				e.mu.Unlock()
				if kind == "active" {
					e.mu.Lock()
					if e.client == c {
						e.streams[name] = true
						if len(e.streams) == 3 {
							e.issue = ""
						}
					}
					e.mu.Unlock()
				}
				if kind != "heartbeat" {
					e.signal()
				}
				return nil
			})
		}
		e.mu.Lock()
		if e.client == c {
			delete(e.streams, name)
			if err != nil {
				e.issue = err.Error()
			}
		}
		e.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(4 * time.Second):
		}
	}
}

// record 原子更新游标和下一次核实时间。非登记事件只推进游标，不保存内容。
func (e *Engine) record(key, kind string, event t3.Event) error {
	return e.DB.Update(func(t *store.Tx) error {
		if event.Cursor != "" {
			t.Put("cursors", key, event.Cursor)
		}
		if kind == "heartbeat" {
			return nil
		}
		// 会话结束后仍需收到后续轮次的事件。重连时只补查已关注的会话。
		for _, f := range store.All[follow](t, "following") {
			if j, ok := latest(t, f.Ref); ok && (kind == "active" || event.Truncated || event.Data.ThreadID == j.Binding.ThreadID) {
				f.Due = 0
				t.Put("following", f.Ref, f)
			}
		}
		var seenAt int64
		duplicate := kind == "event" && !event.Truncated && t.Get("inbox", event.EventID, &seenAt)
		matched := false
		for _, j := range store.All[Job](t, "operations") {
			if j.State != "running" && j.State != "waiting" {
				continue
			}
			if kind == "event" && !event.Truncated {
				// 首次重启的承接轮次可能还未入账。同环境同会话的输入事件先触发复核，
				// 是否撤回则按已知轮次或原卡编号判断，不误撤另一轮的卡。
				if duplicate || !applyThreadEvent(t, &j, event) {
					continue
				}
				matched = true
			}
			j.Next = 0
			t.Put("operations", j.Key, j)
		}
		if matched {
			t.Put("inbox", event.EventID, time.Now().Unix())
		}
		return nil
	})
}

// applyThreadEvent 只在事件足以影响本轮状态时唤醒核对，新的输入事件优先于在途旧回执。
func applyThreadEvent(t *store.Tx, j *Job, event t3.Event) bool {
	d := event.Data
	if d.ThreadID != j.Binding.ThreadID ||
		d.EnvironmentID != "" && j.Binding.EnvironmentID != "" && d.EnvironmentID != j.Binding.EnvironmentID {
		return false
	}
	sameRun := d.RunID == "" || d.RunID == j.Binding.RunID || d.RunID == j.ResultRun
	if event.Name != "thread.needs_input" && event.Name != "thread.input_resolved" {
		return sameRun
	}
	j.InputRevision++
	if event.Name == "thread.input_resolved" {
		sameCard := d.RequestID != "" && slices.Contains(j.Questions, d.RequestID)
		if sameCard || sameRun && (d.RequestID == "" || len(j.Questions) == 0) {
			withdraw(t, *j)
		}
	}
	return true
}

// Start 每个操作只允许一个执行者，通知与核对互不阻塞。
func (e *Engine) Start(ctx context.Context) {
	e.wg.Go(func() {
		tick := time.NewTicker(12 * time.Hour)
		defer tick.Stop()
		for {
			if err := e.Clean(time.Now(), false); err != nil {
				e.mu.Lock()
				e.issue = "本机历史清理失败"
				e.mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	e.wg.Go(func() { e.deliver(ctx) })
	e.wg.Go(func() { e.followThreads(ctx) })
	e.wg.Go(func() {
		busy := map[string]bool{}
		done := make(chan string, 4)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case id := <-done:
				delete(busy, id)
			case <-e.wake:
			case <-tick.C:
			}
			c, ready := e.clientState()
			if !ready {
				continue
			}
			// 为普通派单和轮次核对保留请求槽，避免多个 Git 操作阻塞通知。
			for len(busy) < cap(done) {
				j, ok := e.claim(busy, ready)
				if !ok {
					break
				}
				busy[j.Key] = true
				e.wg.Go(func() {
					if j.State == "preparing" {
						e.prepare(ctx, c, j)
					} else {
						e.work(ctx, c, j)
					}
					done <- j.Key
				})
			}
		}
	})
}

// Wait 等待在途本地事务收尾，调用前先取消宿主上下文。
func (e *Engine) Wait() { e.wg.Wait() }

// claim 本机只限制同时进行的网络请求，已在 T3 执行的任务不占请求槽。
func (e *Engine) claim(busy map[string]bool, ready bool) (Job, bool) {
	var next Job
	err := e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		jobs := store.All[Job](t, "operations")
		preparing := map[string]bool{}
		now := time.Now().Unix()
		for _, j := range jobs {
			switch j.State {
			case "preparing":
				preparing[j.Workspace.Name] = true
				continue
			case "running", "waiting", "uncertain":
			default:
				continue
			}
			if !busy[j.Key] && j.Next <= now {
				next = j
				return nil
			}
		}
		if !ready || c.Pause {
			return nil
		}
		for _, j := range jobs {
			if j.State != "queued" || busy[j.Key] {
				continue
			}
			j.State = "dispatching"
			if j.Workspace.Name != "" && j.Project == "" {
				if preparing[j.Workspace.Name] || len(preparing) >= 2 {
					continue
				}
				j.State = "preparing"
			}
			j.Updated = now
			t.Put("operations", j.Key, j)
			next = j
			break
		}
		return nil
	})
	return next, err == nil && next.Key != ""
}

type backend interface {
	Dispatch(context.Context, t3.Request) (t3.Binding, error)
	Recover(context.Context, string) (t3.Binding, error)
	LookupBinding(context.Context, t3.Binding) (t3.Binding, error)
	Resolve(context.Context, t3.Binding) (t3.Result, error)
}

// work 所有网络操作均在数据库事务外，提交失败后只读核对。
func (e *Engine) work(ctx context.Context, c backend, j Job) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	var err error
	var r t3.Result
	var binding t3.Binding
	dispatch := j.State == "dispatching" || j.State == "uncertain"
	switch j.State {
	case "dispatching":
		binding, err = c.Dispatch(ctx, t3.Request{FallbackModel: j.FallbackModel, Root: j.Root, RuntimeMode: j.RuntimeMode, Key: j.Key, Title: j.Title, Message: j.Message, Model: j.Model, Previous: j.Previous, Project: j.Project, Base: j.Base, Remote: j.Remote, Branch: "bridge/" + strings.ToLower(j.Ref)})
	case "uncertain":
		if j.Revision > 1 {
			err = t3.ErrTaken
		} else {
			binding, err = c.Recover(ctx, j.Key)
			if err == nil && (j.Model.Model != "" && binding.ModelSelection != j.Model || j.Project != "" && j.Project != binding.ProjectID) {
				err = t3.ErrTaken
			}
		}
	default:
		if j.Binding.ProjectID == "" || j.Binding.ModelSelection.Model == "" {
			var resolved t3.Binding
			resolved, err = c.LookupBinding(ctx, j.Binding)
			if err == nil {
				j.Binding = resolved
				// 原生发送回执有时只含线程和轮次，查询后补齐项目。
				if j.Project == "" && !j.Scratch {
					j.Project = resolved.ProjectID
				}
				j.Model = resolved.ModelSelection
			}
		}
		if err == nil {
			r, err = c.Resolve(ctx, j.Binding)
		}
	}
	now := time.Now().Unix()
	failure := e.DB.Update(func(t *store.Tx) error {
		var live Job
		if !t.Get("operations", j.Key, &live) || live.State != j.State {
			return nil
		}
		if live.InputRevision != j.InputRevision {
			// 事件已唤醒下一次核对，保留最新状态并丢弃过期的回执。
			return nil
		}
		j.Updated = now
		// 核对期间关注循环可能已补记历史缺口。
		j.HistoryGap = live.HistoryGap
		j.Error = ""
		switch {
		case dispatch && (errors.Is(err, t3.ErrDenied) || errors.Is(err, t3.ErrNoDefaultModel) || errors.Is(err, t3.ErrInvalidRequest)):
			j.State, j.Error = "failed", err.Error()
			enqueue(t, j, "")
		case err != nil:
			j.Checks++
			j.Error = err.Error()
			j.Next = now + min(60, int64(j.Checks)*4)
			if dispatch {
				j.State = "uncertain"
			}
			// 已有轮次仅需恢复读取。长时间离线不应让用户必须手动重新核对。
			offline := !dispatch && (errors.Is(err, t3.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded))
			if errors.Is(err, t3.ErrTaken) || j.Checks >= 6 && dispatch || j.Checks >= 30 && !offline {
				enterReview(t, &j)
			}
		case dispatch:
			withdrawNotice(t, j.Key+"-review")
			// auto 补充可能沿用正在执行的轮次，只让一个版本负责回报。
			if j.Previous.ThreadID != "" && binding.RunID == j.Previous.RunID {
				mergeSteer(t, &j, binding)
				return nil
			}
			j.Binding = binding
			if j.Previous.ThreadID == "" {
				t.Put("following", j.Ref, follow{Ref: j.Ref})
			}
			if binding.ModelSelection.Model != "" {
				j.Model = binding.ModelSelection
			}
			if j.Project != "" && j.Workspace.Name == "" {
				j.Workspace = workspaceForProject(t, j.Project)
			}
			j.State = "running"
			j.Checks = 0
			j.Next = 0
		default:
			j.Checks = 0
			j.Next = now + 60
			if live.Next == 0 {
				j.Next = now + 15
			}
			if j.Project != "" && j.Workspace.Name == "" {
				j.Workspace = workspaceForProject(t, j.Project)
			}
			apply(t, &j, r, now)
		}
		t.Put("operations", j.Key, j)
		return nil
	})
	if failure != nil {
		e.mu.Lock()
		e.issue = "无法保存任务，请检查磁盘并重启"
		e.mu.Unlock()
	}
}

// enterReview 结束当前输入周期并为原轮次登记一次核对提醒。
func enterReview(t *store.Tx, j *Job) {
	// 先按当前输入周期撤回旧卡，避免核对时展示已经无法确认的问题。
	finishWaiting(t, j)
	j.State = "review"
	enqueue(t, *j, "")
}

// finishWaiting 撤回原卡并清空输入周期，返回等待时按新确认的问题登记通知。
func finishWaiting(t *store.Tx, j *Job) {
	withdraw(t, *j)
	j.Waiting, j.WaitingSerial = 0, 0
	j.Questions = nil
}

// apply 在保存结果的同一事务生成通知。有明确请求标识时立即入队。
func apply(t *store.Tx, j *Job, r t3.Result, now int64) {
	// 成功回读才关闭曾被拒收的核对提醒，保留失败回查时的补发机会。
	withdrawNotice(t, j.Key+"-review")
	j.State = r.State
	if r.State == "waiting" {
		// 保留源轮次，承接轮次也可以发出对应的提问和解决事件。
		j.ResultRun = r.ResultRun
		previousID := ""
		// 对比请求集合，连续换题时原子撤回上一张卡，列表重排不产生新卡。
		if !sameQuestionIDs(j.Questions, r.Questions) {
			if j.Waiting != 0 {
				previousID = noticeID(*j)
				withdraw(t, *j)
			}
			j.Waiting = 0
			j.Questions = r.Questions
		}
		if j.Waiting == 0 {
			startWaiting(t, j, now)
		}
		if j.Binding.EnvironmentID == "" {
			j.Binding.EnvironmentID = r.EnvironmentID
		}
		j.Next = now + 5
		if len(j.Questions) > 0 || now-j.Waiting >= 10 {
			enqueue(t, *j, previousID)
		}
		return
	}
	finishWaiting(t, j)
	if r.State == "running" {
		return
	}
	j.ResultRun = r.ResultRun
	if j.SingleRun {
		settleSingleRun(t, j)
	}
	refreshFollow(t, j.Ref)
	// 完成时只允许状态的轮次，即便稍后重新开启正文，也不能误报缺文。
	j.Allowed = j.Allowed && config(t).Summary
	if j.Allowed {
		j.Summary = r.Text
	}
	enqueue(t, *j, "")
}

// sameQuestionIDs 比较请求集合，保留 T3 返回的原始显示顺序。
func sameQuestionIDs(previous, current []string) bool {
	if len(previous) != len(current) {
		return false
	}
	for _, id := range current {
		if !slices.Contains(previous, id) {
			return false
		}
	}
	return true
}
