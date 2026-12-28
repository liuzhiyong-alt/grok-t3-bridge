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
	"slices"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Model                                     t3.Model
	Pause, Quiet, QueryOnly, Summary, Enabled bool
	Route, Probe, Project, Base, Alias, Root  string
	Remote                                    bool
}
type Job struct {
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
	Request  string `json:"request_id"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	Ref      string `json:"task_ref"`
	Expected int    `json:"expected_revision"`
	Revision int    `json:"revision"`
	Target   struct {
		Alias  string `json:"project_alias"`
		Intent string `json:"intent"`
	} `json:"target"`
	Profile string `json:"profile"`
}
type View struct {
	Ref          string `json:"task_ref"`
	Revision     int    `json:"revision"`
	State        string `json:"state"`
	Title        string `json:"title,omitempty"`
	Summary      string `json:"summary,omitempty"`
	Notification string `json:"notification"`
}
type Engine struct {
	DB       *store.DB
	mu       sync.RWMutex
	client   *t3.Client
	models   []t3.Model
	streams  map[string]bool
	issue    string
	route    delivery.Route
	wake     chan struct{}
	lastPing string
	lastCall int64
	beats    map[string]int64
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}
type Status struct {
	Config       Config
	Models       []t3.Model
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
		for _, j := range store.All[Job](t, "operations") {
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

// config 读取当前策略快照，缺省禁止写入和外发。
func config(t *store.Tx) Config { var c Config; t.Get("settings", "policy", &c); return c }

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

// clientState 只共享不可变客户端及模型清单。
func (e *Engine) clientState() (*t3.Client, []t3.Model, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.client, e.models, e.client != nil && len(e.streams) == len(t3.Events)
}

// Status 仅供本地桌面使用，正文、请求摘要和凭据不进界面。
func (e *Engine) Status() (Status, error) {
	e.mu.RLock()
	beats := map[string]int64{}
	for n, tm := range e.beats {
		beats[n] = tm
	}
	s := Status{LastCall: e.lastCall, Beats: beats, Models: e.models, Streams: len(e.streams), Issue: e.issue, Probe: e.lastPing}
	if e.client != nil {
		s.Expires = e.client.Expires
	}
	e.mu.RUnlock()
	err := e.DB.Update(func(t *store.Tx) error {
		s.Config = config(t)
		s.Jobs = store.All[Job](t, "operations")
		s.Notices = store.All[delivery.Entry](t, "outbox")
		for i := range s.Jobs {
			s.Jobs[i].Message = ""
			s.Jobs[i].Digest = ""
		}
		return nil
	})
	return s, err
}

// visible 按创建时与当前策略中更严格的权限裁剪。
func visible(t *store.Tx, j Job, c Config) View {
	v := View{Ref: j.Ref, Revision: j.Revision, State: j.State, Notification: "off"}
	if j.Route != "" && c.Route == j.Route && !c.QueryOnly {
		v.Notification = "enabled"
	}
	if j.Allowed && c.Summary {
		v.Title = delivery.Safe(j.Title, 70)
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

// Call 为受限工具提供唯一入口，禁止枚举或操作未登记会话。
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
	_, models, ready := e.clientState()
	var output any
	err := e.DB.Update(func(t *store.Tx) error {
		c := config(t)
		if !c.Enabled {
			return errors.New("请先在 Bridge 确认连接并开放派单")
		}
		switch method {
		case "task_list", "task_get":
			list := []View{}
			jobs := store.All[Job](t, "operations")
			slices.Reverse(jobs)
			for _, j := range jobs {
				if j.Project != "" && j.Project != c.Project {
					continue
				}
				if method == "task_get" {
					if j.Ref == in.Ref && (in.Revision == 0 || j.Revision == in.Revision) {
						output = visible(t, j, c)
						return nil
					}
					continue
				}
				if current, _ := latest(t, j.Ref); current.Key == j.Key {
					list = append(list, visible(t, j, c))
				}
				if len(list) >= 50 {
					break
				}
			}
			if method == "task_get" {
				return errors.New("TASK_NOT_FOUND")
			}
			output = list
			return nil
		case "task_submit", "task_followup":
			j, err := register(t, c, method, in, models, ready)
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
func register(t *store.Tx, c Config, method string, in Input, models []t3.Model, ready bool) (Job, error) {
	var j Job
	if strings.TrimSpace(in.Request) == "" || len(in.Request) > 160 || strings.TrimSpace(in.Message) == "" || len(in.Message) > 32000 {
		return j, errors.New("INVALID_REQUEST")
	}
	data, _ := json.Marshal(in)
	digest := fmt.Sprintf("%x", sha256.Sum256(append([]byte(method), data...)))
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(in.Request)))
	var key string
	if t.Get("requests", id, &key) {
		if !t.Get("operations", key, &j) || j.Digest != digest {
			return Job{}, errors.New("REQUEST_CONFLICT")
		}
		if j.Project != "" && j.Project != c.Project {
			return Job{}, errors.New("PROJECT_DISABLED")
		}
		return j, nil
	}
	if in.Profile != "" {
		return j, errors.New("UNSUPPORTED_PROFILE")
	}
	if c.Pause || !ready || c.Route == "" && !c.QueryOnly {
		return j, errors.New("BRIDGE_PAUSED")
	}
	now := time.Now().Unix()
	j = Job{Key: rand.Text(), Digest: digest, Created: now, Updated: now, Message: in.Message, Title: strings.TrimSpace(in.Title), Revision: 1, Ref: strings.ToUpper(rand.Text()[:8]), State: "queued", Model: c.Model, Allowed: c.Summary, Route: c.Route}
	if c.QueryOnly {
		j.Route = ""
	}
	if method == "task_followup" {
		old, ok := latest(t, in.Ref)
		if !ok || old.Revision != in.Expected || old.State != "completed" {
			return j, errors.New("REVISION_CONFLICT")
		}
		if old.Project != "" && old.Project != c.Project {
			return j, errors.New("PROJECT_DISABLED")
		}
		j.Ref, j.Title, j.Revision, j.Previous, j.Model, j.Project = old.Ref, old.Title, old.Revision+1, old.Binding, old.Model, old.Project
		j.Root = old.Root
		j.Base = old.Base
		j.Remote = old.Remote
		j.Previous.RunID = old.ResultRun
		j.Allowed = j.Allowed && old.Allowed
	} else {
		if j.Title == "" || len(j.Title) > 240 || in.Ref != "" {
			return j, errors.New("INVALID_TITLE")
		}
		if in.Target.Alias != "" && in.Target.Alias != "scratch" {
			if c.Project == "" || in.Target.Alias != c.Alias || in.Target.Intent != "develop" || c.Base == "" {
				return j, errors.New("PROJECT_DISABLED")
			}
			j.Root = c.Root
			j.Project, j.Base, j.Remote, j.Allowed = c.Project, c.Base, c.Remote, false
		} else if in.Target.Intent != "" && in.Target.Intent != "scratch" {
			return j, errors.New("UNSUPPORTED_INTENT")
		}
		if _, exists := latest(t, j.Ref); exists {
			return j, errors.New("RETRY")
		}
	}
	if !slices.Contains(models, j.Model) {
		return j, errors.New("MODEL_UNAVAILABLE")
	}
	count := 0
	for _, item := range store.All[Job](t, "operations") {
		if item.State == "queued" {
			count++
		}
	}
	if count >= 20 {
		return j, errors.New("QUEUE_FULL")
	}
	t.Put("requests", id, j.Key)
	t.Put("tasks", j.Ref, j.Key)
	t.Put("operations", j.Key, j)
	return j, nil
}
