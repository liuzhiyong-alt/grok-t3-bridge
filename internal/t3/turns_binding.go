package t3

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"
)

type thread struct {
	ThreadID, LatestRunID, ActiveRunID, ProjectID, EnvironmentID, Link string
	ProviderInstanceID, Model, RuntimeMode                             string
	Branch, ArchivedAt                                                 string
	Archived, ReadOnly                                                 bool
	PendingRequestCount                                                int
	PendingQuestionRequestIDs                                          []string
	RunCount                                                           int
	MovedTo                                                            any
}

type threadRun struct {
	Ordinal                          int
	RunID, ProviderInstanceID, Model string
}

type threadDetails struct {
	Thread     thread
	RecentRuns []threadRun
}

// modelSelection 返回 T3 会话当前配置的模型，用于追问前检查。
func (t thread) modelSelection() Model {
	return Model{InstanceID: t.ProviderInstanceID, Model: t.Model}
}

// threadArgs 将已确认的环境与会话 ID 一起传给 T3。
func threadArgs(b Binding) object {
	args := object{"threadId": b.ThreadID}
	if b.EnvironmentID != "" {
		args["environmentId"] = b.EnvironmentID
	}
	return args
}

// BindingScope 核对 T3 会话链接，并从含环境的链接补齐 environmentId。
func BindingScope(b Binding) (Binding, error) {
	ref := b.Link
	if start := strings.LastIndex(ref, "]("); start >= 0 && strings.HasSuffix(ref, ")") {
		ref = ref[start+2 : len(ref)-1]
	}
	if strings.HasPrefix(ref, "<") && strings.HasSuffix(ref, ">") {
		ref = ref[1 : len(ref)-1]
	}
	var env, id string
	var ok bool
	switch {
	case strings.HasPrefix(ref, "t3-thread://v2/"):
		// v2 使用原始 ID。百分号可能属于 ID 本身。
		env, id, ok = strings.Cut(strings.TrimPrefix(ref, "t3-thread://v2/"), "/")
	case strings.HasPrefix(ref, "https://app.t3.codes/threads/"), strings.HasPrefix(ref, "t3code://threads/"):
		u, err := url.Parse(ref)
		if err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return Binding{}, ErrTaken
		}
		prefix := "/"
		if u.Scheme == "https" {
			prefix = "/threads/"
		}
		env, id, ok = strings.Cut(strings.TrimPrefix(u.EscapedPath(), prefix), "/")
		var errEnv, errID error
		env, errEnv = url.PathUnescape(env)
		id, errID = url.PathUnescape(id)
		if errEnv != nil || errID != nil {
			return Binding{}, ErrTaken
		}
	default:
		return b, nil
	}
	if !ok || env == "" || id != b.ThreadID || b.EnvironmentID != "" && b.EnvironmentID != env {
		return Binding{}, ErrTaken
	}
	b.EnvironmentID = env
	return b, nil
}

// inspect 从指定环境读取会话元数据并核对归属，不读取回复正文。
func (c *Client) inspect(ctx context.Context, b Binding, runLimit int) (threadDetails, error) {
	var d threadDetails
	b, err := BindingScope(b)
	if err != nil || b.ThreadID == "" {
		return d, ErrTaken
	}
	args := threadArgs(b)
	args["limit"], args["runLimit"], args["maxCharsPerItem"] = 1, runLimit, 1
	if err := c.tool(ctx, "t3_thread_read", args, &d); err != nil {
		return d, err
	}
	t := &d.Thread
	if t.ThreadID != b.ThreadID || b.ProjectID != "" && t.ProjectID != b.ProjectID ||
		t.MovedTo != nil || b.Branch != "" && t.Branch != b.Branch ||
		t.EnvironmentID != "" && b.EnvironmentID != "" && t.EnvironmentID != b.EnvironmentID {
		return threadDetails{}, ErrTaken
	}
	if t.EnvironmentID == "" {
		t.EnvironmentID = b.EnvironmentID
	}
	if t.Link == "" {
		t.Link = b.Link
	}
	scope, err := BindingScope(Binding{ThreadID: t.ThreadID, EnvironmentID: t.EnvironmentID, Link: t.Link})
	if err != nil {
		return threadDetails{}, err
	}
	t.EnvironmentID = scope.EnvironmentID
	return d, nil
}

// LookupBinding 按 T3 返回的会话与轮次补齐绑定。省略轮次时使用最新轮次。
func (c *Client) LookupBinding(ctx context.Context, b Binding) (Binding, error) {
	if b.RunID == "" && b.MessageID != "" {
		return Binding{}, ErrTaken
	}
	runLimit := 1
	if b.RunID != "" {
		runLimit = 50
	}
	d, err := c.inspect(ctx, b, runLimit)
	if err != nil {
		return Binding{}, err
	}
	t := d.Thread
	if b.RunID == "" {
		b.RunID = t.LatestRunID
	}
	if t.ProjectID == "" || b.RunID == "" {
		return Binding{}, ErrTaken
	}
	// 指定历史轮次时，不能用当前会话配置推断该轮使用的模型。
	var model Model
	for _, run := range d.RecentRuns {
		if run.RunID == b.RunID {
			model = Model{InstanceID: run.ProviderInstanceID, Model: run.Model}
			break
		}
	}
	if model == (Model{}) && b.RunID == t.LatestRunID {
		model = t.modelSelection()
	}
	if model.InstanceID == "" || model.Model == "" || b.ModelSelection != (Model{}) && b.ModelSelection != model {
		return Binding{}, ErrTaken
	}
	b.ProjectID, b.EnvironmentID, b.Link, b.ModelSelection = t.ProjectID, t.EnvironmentID, t.Link, model
	return b, nil
}

// Recover 在首次派单回执丢失时按原请求号查会话，只恢复尚无其他轮次的会话。
func (c *Client) Recover(ctx context.Context, key string) (Binding, error) {
	if key == "" {
		return Binding{}, ErrTaken
	}
	var list struct {
		Threads    []thread
		NextCursor *int
	}
	if err := c.tool(ctx, "t3_thread_list", object{"allProjects": true, "clientRequestId": key}, &list); err != nil {
		return Binding{}, err
	}
	if len(list.Threads) != 1 || list.NextCursor != nil {
		return Binding{}, errors.New("无法确认唯一会话")
	}
	row := list.Threads[0]
	d, err := c.inspect(ctx, Binding{ThreadID: row.ThreadID, ProjectID: row.ProjectID, Link: row.Link, EnvironmentID: row.EnvironmentID}, 2)
	if err != nil {
		return Binding{}, err
	}
	t := d.Thread
	if len(d.RecentRuns) != 1 || t.RunCount > 1 {
		return Binding{}, ErrTaken
	}
	run := d.RecentRuns[0]
	if run.RunID == "" || t.LatestRunID != "" && t.LatestRunID != run.RunID {
		return Binding{}, ErrTaken
	}
	model := Model{InstanceID: run.ProviderInstanceID, Model: run.Model}
	if model == (Model{}) {
		model = t.modelSelection()
	}
	return Binding{ThreadID: t.ThreadID, ProjectID: t.ProjectID, RunID: run.RunID, EnvironmentID: t.EnvironmentID, Link: t.Link, ModelSelection: model, Branch: t.Branch}, nil
}

// ObservedRun 是从已关注会话发现的后续轮次。HistoryGap 表示窗口缺少上一轮结果。
type ObservedRun struct {
	Binding
	HistoryGap bool
}

// NextBinding 从实际交付轮次向后逐轮补查。只读本会话元数据，模型可由用户在 T3 更换。
func (c *Client) NextBinding(ctx context.Context, b Binding, resultRun string) (ObservedRun, error) {
	// 用户可能更换工作分支，关注关系只绑定环境和会话。
	b.Branch = ""
	d, err := c.inspect(ctx, b, 50)
	if err != nil {
		return ObservedRun{}, err
	}
	t := d.Thread
	if resultRun == "" {
		resultRun = b.RunID
	}
	if t.LatestRunID == "" || t.LatestRunID == resultRun || t.LatestRunID == b.RunID {
		return ObservedRun{}, nil
	}
	// T3 不保证数组方向。缺失上一轮结果时使用会话元数据确认的最新轮。
	sort.SliceStable(d.RecentRuns, func(i, j int) bool { return d.RecentRuns[i].Ordinal < d.RecentRuns[j].Ordinal })
	next := ObservedRun{Binding: Binding{ThreadID: t.ThreadID, EnvironmentID: t.EnvironmentID, ProjectID: t.ProjectID, Link: t.Link, RunID: t.LatestRunID}, HistoryGap: true}
	for i, r := range d.RecentRuns {
		if r.RunID == resultRun {
			next.HistoryGap = false
			if i+1 < len(d.RecentRuns) && d.RecentRuns[i+1].RunID != "" {
				next.RunID = d.RecentRuns[i+1].RunID
			}
			break
		}
	}
	return next, nil
}
