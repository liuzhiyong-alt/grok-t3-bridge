// Package tasks 负责单个可信 Bot 的任务、会话与版本绑定。
package tasks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/version"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Model                                    t3.Model // 保留旧版用户选定的模型，仅在 T3 没有默认模型时使用。
	CodeRoot, WorkRoot                       string
	Pause, Quiet, QueryOnly, Summary         bool
	Route, Probe, Project, Base, Alias, Root string
	Remote                                   bool
}
type Job struct {
	Source     string `json:",omitempty"` // 登记渠道，不推断发言人。
	HistoryGap bool   `json:",omitempty"`

	SingleRun                                                                 bool
	Questions                                                                 []string
	WaitingSerial, InputRevision                                              uint64
	FallbackModel                                                             t3.Model
	Scratch                                                                   bool
	Workspace                                                                 t3.Workspace
	Checkouts                                                                 []t3.WorkspaceCheckout
	RuntimeMode                                                               string
	PrepareOnly                                                               bool
	Root                                                                      string
	Key, Digest, Title, Message, Ref, State, ResultRun, Summary, Route, Error string
	Revision, Checks                                                          int
	Created, Updated, Next, Waiting                                           int64
	Allowed                                                                   bool
	Binding, Previous                                                         t3.Binding
	Model                                                                     t3.Model
	Project, Base                                                             string
	Remote                                                                    bool
}
type Input struct {
	Compact       bool          `json:"compact,omitempty"`
	Workspace     *t3.Workspace `json:"workspace,omitempty"`
	ProjectID     string        `json:"project_id,omitempty"`
	ThreadID      string        `json:"thread_id,omitempty"`
	RunID         string        `json:"run_id,omitempty"`
	EnvironmentID string        `json:"environment_id,omitempty"`
	Model         *t3.Model     `json:"model,omitempty"`
	RuntimeMode   string        `json:"runtime_mode,omitempty"`
	Offset        int           `json:"offset,omitempty"`
	Limit         int           `json:"limit,omitempty"`
	Request       string        `json:"request_id"`
	Title         string        `json:"title"`
	Message       string        `json:"message"`
	Ref           string        `json:"task_ref"`
	Expected      int           `json:"expected_revision"`
	Revision      int           `json:"revision"`
	Target        struct {
		Alias  string `json:"project_alias"`
		Intent string `json:"intent"`
	} `json:"target"`
	Profile string `json:"profile"`
}
type View struct {
	UpdatedAt    string   `json:"updated_at,omitempty"`
	Source       string   `json:"source"`
	Attention    []string `json:"attention,omitempty"`
	Following    bool     `json:"following"`
	ResultRun    string   `json:"result_run_id,omitempty"`
	Questions    []string `json:"question_ids,omitempty"`
	Workspace    string   `json:"workspace,omitempty"`
	Project      string   `json:"project_id,omitempty"`
	Thread       string   `json:"thread_id,omitempty"`
	Environment  string   `json:"environment_id,omitempty"`
	Run          string   `json:"run_id,omitempty"`
	Link         string   `json:"link,omitempty"`
	Error        string   `json:"error,omitempty"`
	Ref          string   `json:"task_ref"`
	Revision     int      `json:"revision"`
	State        string   `json:"state"`
	Title        string   `json:"title,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	Notification string   `json:"notification"`

	WorkspaceRoot string                 `json:"workspace_root,omitempty"`
	Checkouts     []t3.WorkspaceCheckout `json:"worktrees,omitempty"`
}
type Engine struct {
	DB        *store.DB
	mu        sync.RWMutex
	client    *t3.Client
	connected bool
	streams   map[string]bool
	issue     string
	route     delivery.Route
	wake      chan struct{}
	lastPing  string
	lastCall  int64
	beats     map[string]int64
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// TaskHint 只给本机任务中心提供当前轮的提示和投递状态。
type TaskHint struct {
	Attention    []string
	Notification string
}

type Status struct {
	Hints     map[string]TaskHint
	Following map[string]bool
	Connected bool
	Config    Config

	Streams      int
	Issue, Probe string
	Expires      int64
	LastCall     int64
	Beats        map[string]int64
	Jobs         []Job
	Notices      []delivery.Entry
}

// New 恢复中断状态。未确认的提交只能查证，禁止回到待派发队列。
func New(db *store.DB) (*Engine, error) {
	e := &Engine{DB: db, beats: map[string]int64{}, wake: make(chan struct{}, 1)}
	err := db.Update(func(t *store.Tx) error {
		for _, id := range t.IDs("following") {
			refreshFollow(t, id)
		}
		for _, j := range store.All[Job](t, "operations") {
			if j.State == "preparing" {
				j.State = "queued"
				t.Put("operations", j.Key, j)
			}
			if j.State == "dispatching" {
				j.State = "uncertain"
				j.Next = 0
				t.Put("operations", j.Key, j)
			}
			if j.State == "running" || j.State == "waiting" {
				j.Next = 0
				t.Put("operations", j.Key, j)
			}
		}
		for _, n := range store.All[delivery.Entry](t, "outbox") {
			if n.State == "sending" {
				n.State = "unknown"
				t.Put("outbox", n.Notice.ID, n)
			}
		}
		return nil
	})
	return e, err
}

// config 读取个人设置，空路径使用本机开发目录。
func config(t *store.Tx) Config {
	c := Config{Summary: true}
	t.Get("settings", "policy", &c)
	home, _ := os.UserHomeDir()
	if c.CodeRoot == "" {
		c.CodeRoot = filepath.Join(home, "develop", "code-space")
	}
	if c.WorkRoot == "" {
		c.WorkRoot = filepath.Join(home, "develop", "workspaces")
	}
	return c
}

// Configure 在事务中调整本机策略，只允许管理窗口调用。
func (e *Engine) Configure(change func(*Config) error) error {
	return e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		if err := change(&c); err != nil {
			return err
		}
		t.Put("settings", "policy", c)
		return nil
	})
}

// clientState 读取当前连接，事件订阅中断时仍能派单。
func (e *Engine) clientState() (*t3.Client, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.client, e.client != nil && e.client.Valid()
}

// Status 仅供本地桌面使用，正文、请求摘要和凭据不进界面。
func (e *Engine) Status() (Status, error) {
	e.mu.RLock()
	beats := map[string]int64{}
	for n, tm := range e.beats {
		beats[n] = tm
	}
	s := Status{LastCall: e.lastCall, Beats: beats, Streams: len(e.streams), Issue: e.issue, Probe: e.lastPing}
	if e.client != nil {
		s.Expires = e.client.Expires
		s.Connected = e.client.Valid() && e.connected
	}
	e.mu.RUnlock()
	err := e.DB.Update(func(t *store.Tx) error {
		s.Config = config(t)
		s.Following = map[string]bool{}
		for _, ref := range t.IDs("following") {
			if current, ok := latest(t, ref); ok {
				s.Following[current.Key] = true
			}
		}
		s.Jobs = store.All[Job](t, "operations")
		s.Notices = store.All[delivery.Entry](t, "outbox")
		// 复用已读的通知快照，避免桌面刷新时对每条历史记录再次查库。
		states := make(map[string]string, len(s.Notices))
		for _, entry := range s.Notices {
			states[entry.Notice.ID] = entry.State
		}
		s.Hints = make(map[string]TaskHint, len(s.Jobs))
		for i := range s.Jobs {
			j := &s.Jobs[i]
			s.Hints[j.Key] = TaskHint{Attention: j.attention(s.Config), Notification: states[noticeID(*j)]}
			s.Jobs[i].Message = ""
			s.Jobs[i].Digest = ""
		}
		return nil
	})
	return s, err
}

// visible 按创建时与当前策略中更严格的权限裁剪。
func visible(t *store.Tx, j Job, c Config) View {
	v := View{
		UpdatedAt: j.updatedAt(), Source: j.source(), Attention: j.attention(c),
		Following: follows(t, j.Ref), ResultRun: j.ResultRun, Questions: j.Questions,
		Workspace: j.Workspace.Name, Project: j.Project, Thread: j.Binding.ThreadID,
		Environment: j.Binding.EnvironmentID, Run: j.Binding.RunID, Link: j.Binding.Link,
		Error: j.Error, Title: j.Title, Ref: j.Ref, Revision: j.Revision, State: j.State, Notification: "off",
	}
	if j.PrepareOnly {
		v.WorkspaceRoot, v.Checkouts = j.Root, j.Checkouts
	}
	if j.Route != "" && c.Route == j.Route && !c.QueryOnly {
		v.Notification = "enabled"
		if c.Quiet {
			v.Notification = "paused"
		}
	}
	if j.Allowed && c.Summary {
		v.Summary = j.Summary
	}
	var n delivery.Entry
	if t.Get("outbox", noticeID(j), &n) {
		v.Notification = n.State
	}
	return v
}

// latest 读取当前任务的最新执行版本。
func latest(t *store.Tx, ref string) (Job, bool) {
	var key string
	var j Job
	ok := t.Get("tasks", ref, &key) && t.Get("operations", key, &j)
	return j, ok
}

// Call 处理 Bridge 自有任务，T3 原生调用走 Native。
func (e *Engine) Call(method string, in Input) (any, error) {
	e.mu.Lock()
	e.lastCall = time.Now().Unix()
	e.mu.Unlock()
	if method == "bridge_ping" {
		code := rand.Text()[:8]
		e.mu.Lock()
		e.lastPing = code
		e.mu.Unlock()
		return map[string]string{"version": version.Current, "verification": code}, nil
	}
	if method == "task_unwatch" {
		return e.Unwatch(in.Ref)
	}
	if method == "task_track" {
		return e.trackExisting(in)
	}
	_, ready := e.clientState()
	var output any
	err := e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		switch method {
		case "workspace_list":
			output = store.All[t3.Workspace](t, "workspaces")
			return nil
		case "task_list", "task_get":
			list := []View{}
			jobs := store.All[Job](t, "operations")
			slices.Reverse(jobs)
			for _, j := range jobs {
				if in.ProjectID != "" && j.Project != in.ProjectID || in.ThreadID != "" && j.Binding.ThreadID != in.ThreadID {
					continue
				}
				if method == "task_get" {
					if j.Ref == in.Ref && (in.Revision == 0 || j.Revision == in.Revision) {
						refreshFollow(t, j.Ref)
						output = visible(t, j, c)
						return nil
					}
					continue
				}
				if current, _ := latest(t, j.Ref); current.Key == j.Key {
					if in.Offset > 0 {
						in.Offset--
						continue
					}
					if in.ThreadID != "" {
						refreshFollow(t, j.Ref)
					}
					v := visible(t, j, c)
					if in.Compact {
						v.Summary = ""
					}
					list = append(list, v)
				}
				if in.Limit > 0 && len(list) >= in.Limit {
					break
				}
			}
			if method == "task_get" {
				return errors.New("TASK_NOT_FOUND")
			}
			output = list
			return nil
		case "task_submit", "task_followup", "workspace_prepare":
			j, err := register(t, c, method, in, ready)
			if err != nil {
				return err
			}
			output = visible(t, j, c)
			return nil
		default:
			return errors.New("UNKNOWN_TOOL")
		}
	})
	e.signal()
	return output, err
}

// register 原子去重、检查任务版本并预留一条可恢复操作。
func register(t *store.Tx, c Config, method string, in Input, ready bool) (Job, error) {
	var j Job
	if strings.TrimSpace(in.Request) == "" || method != "workspace_prepare" && strings.TrimSpace(in.Message) == "" {
		return j, errors.New("INVALID_REQUEST")
	}
	data, _ := json.Marshal(in)
	digest := fmt.Sprintf("%x", sha256.Sum256(append([]byte(method), data...)))
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(in.Request)))
	var key string
	var failed Job
	if t.Get("requests", id, &key) {
		if !t.Get("operations", key, &j) || j.Digest != digest {
			return Job{}, errors.New("REQUEST_CONFLICT")
		}
		// 只有在工作区准备阶段失败才可按同号恢复，此时还没有向 T3 发消息。
		if j.State != "failed" || j.Project != "" || j.Workspace.Name == "" || j.Previous.ThreadID != "" {
			return j, nil
		}
		failed = j
	}
	if c.Pause {
		return j, errors.New("BRIDGE_PAUSED")
	}
	if !ready {
		return j, errors.New("请连接 T3 或更新授权")
	}
	j = newJob(c, in.Title)
	if failed.Key != "" {
		j.Ref, j.Revision = failed.Ref, failed.Revision+1
	}
	j.Digest, j.Message, j.RuntimeMode = digest, in.Message, in.RuntimeMode
	j.FallbackModel = c.Model
	if in.Model != nil {
		j.Model = *in.Model
	}
	if method == "task_followup" {
		old, ok := latest(t, in.Ref)
		if !ok || old.Revision != in.Expected || old.Binding.ThreadID == "" {
			return j, errors.New("REVISION_CONFLICT")
		}
		j.Ref, j.Title, j.Revision, j.Previous, j.Model = old.Ref, old.Title, old.Revision+1, old.Binding, old.Model
		j.Project, j.Root, j.Workspace, j.Scratch = old.Project, old.Root, old.Workspace, old.Scratch
		if old.ResultRun != "" {
			j.Previous.RunID = old.ResultRun
		}
	} else {
		j.PrepareOnly = method == "workspace_prepare"
		if j.PrepareOnly && in.Workspace == nil {
			return j, errors.New("需要指定需求")
		}
		if in.Workspace != nil {
			if in.ProjectID != "" || in.Target.Alias != "" || strings.TrimSpace(in.Workspace.Name) == "" {
				return j, errors.New("请指定唯一需求名称")
			}
			j.Workspace = *in.Workspace
			j.Workspace.Name = strings.TrimSpace(j.Workspace.Name)
			j.Workspace.Root, j.Workspace.ProjectID = "", ""
			if j.Title == "" {
				j.Title = j.Workspace.Name
			}
		} else if in.ProjectID != "" {
			j.Project = in.ProjectID
			// Bridge 已知的需求从 Git 重新核对各仓身份、分支和目录后再启动。
			if w := workspaceForProject(t, in.ProjectID); w.Name != "" {
				j.Workspace = w
				j.Project = ""
			}
		} else if in.Target.Alias != "" && in.Target.Alias != "scratch" {
			// 兼容升级前保存的项目引用。
			if c.Project == "" || in.Target.Alias != c.Alias {
				return j, errors.New("未知旧版别名，请传 project_id 或 workspace")
			}
			j.Project, j.Root, j.Base, j.Remote = c.Project, c.Root, c.Base, c.Remote
		} else if in.Target.Intent != "" && in.Target.Intent != "scratch" {
			return j, errors.New("需要指定项目")
		}
		j.Scratch = j.Project == "" && j.Workspace.Name == ""
		if j.Title == "" || in.Ref != "" {
			return j, errors.New("INVALID_TITLE")
		}
	}
	t.Put("requests", id, j.Key)
	t.Put("tasks", j.Ref, j.Key)
	t.Put("operations", j.Key, j)
	return j, nil
}

// newJob 为异步派单和原生跟踪共用通知偏好及短引用。
func newJob(c Config, title string) Job {
	now := time.Now().Unix()
	j := Job{Source: "bridge", Key: rand.Text(), Ref: strings.ToUpper(rand.Text()[:8]), Title: strings.TrimSpace(title), Created: now, Updated: now, State: "queued", Revision: 1, Allowed: c.Summary}
	if !c.QueryOnly {
		j.Route = c.Route
	}
	return j
}
