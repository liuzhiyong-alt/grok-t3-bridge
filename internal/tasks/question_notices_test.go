package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/delivery"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/store"
	"github.com/liuzhiyong-alt/grok-t3-bridge/internal/t3"
)

// questionJob 登记一条原生轮次，用于测试识别、入队与发送的边界。
func questionJob(t *testing.T, e *Engine) Job {
	t.Helper()
	b := t3.Binding{ThreadID: "question-thread", EnvironmentID: "mac", RunID: "r", Link: "t3-thread://v2/mac/question-thread"}
	if _, err := e.track(b, "选择题"); err != nil {
		t.Fatal(err)
	}
	j, ok := e.claim(nil, true)
	if !ok {
		t.Fatal("未认领测试轮次")
	}
	return j
}

// saveResult 模拟一次核对后的原子提交，并保留事件已更新的任务字段。
func saveResult(t *testing.T, e *Engine, key string, r t3.Result, now int64) {
	t.Helper()
	if err := e.DB.Update(func(tx *store.Tx) error {
		var j Job
		if !tx.Get("operations", key, &j) {
			return errors.New("测试任务不存在")
		}
		apply(tx, &j, r, now)
		tx.Put("operations", j.Key, j)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestQuestionNoticeReadOnce 验证明确信息立即入队，补读在事务外，缺失原文仍保留请求标识。
func TestQuestionNoticeReadOnce(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	ctx := context.Background()
	now := int64(100)
	card := json.RawMessage(`{"questions":[{"id":"q1","options":[{"label":" A ","description":"说明"}]}],"future":{"id":9007199254740993}}`)
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"known", "missing"}}, now)
	restarted, err := New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	e = restarted
	var reads []string
	read := func(_ context.Context, b t3.Binding, id string) (json.RawMessage, error) {
		if b.ThreadID != j.Binding.ThreadID || b.EnvironmentID != j.Binding.EnvironmentID {
			t.Fatalf("读到了其他环境或会话：%+v", b)
		}
		// 补读期间可继续查询本机账本，通知仍可撤回。
		s, err := e.Status()
		if err != nil || s.Notices[len(s.Notices)-1].State != "pending" {
			t.Fatalf("读取期间未保持待发状态：%v", err)
		}
		reads = append(reads, id)
		if id == "missing" {
			return nil, errors.New("旧版不支持读取")
		}
		return card, nil
	}
	first, ok := e.take(ctx, "test", now, read)
	if !ok || !reflect.DeepEqual(first.Notice.Questions, []string{"known", "missing"}) ||
		string(first.Notice.QuestionBodies["known"]) != string(card) || len(first.Notice.QuestionBodies) != 1 {
		t.Fatalf("卡片正文或索引不完整：%+v", first)
	}
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"missing", "known"}}, now+1)
	if _, ok = e.take(ctx, "test", now+1, read); ok {
		t.Fatal("重复检查或列表重排生成了通知")
	}
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"known", "missing", "new"}}, now+2)
	next, ok := e.take(ctx, "test", now+2, read)
	if !ok || next.Notice.ID == first.Notice.ID || len(next.Notice.QuestionBodies) != 2 ||
		!reflect.DeepEqual(reads, []string{"known", "missing", "new"}) {
		t.Fatalf("连续换题重复读原卡或漏读新卡：%+v，%v", next, reads)
	}
}

// TestQuestionReadRespectsPolicy 验证仅状态模式、读取期间撤回与权限收紧。
func TestQuestionReadRespectsPolicy(t *testing.T) {
	for _, action := range []string{"仅状态", "关闭正文", "原卡已回答"} {
		t.Run(action, func(t *testing.T) {
			e, _ := testEngine(t)
			j := questionJob(t, e)
			ctx := context.Background()
			if action == "仅状态" {
				if err := e.Configure(func(c *Config) error { c.Summary = false; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"card"}}, 100)
			n, ok := e.take(ctx, "test", 100, func(context.Context, t3.Binding, string) (json.RawMessage, error) {
				switch action {
				case "仅状态":
					t.Fatal("仅状态时读取了原卡")
				case "关闭正文":
					if err := e.Configure(func(c *Config) error { c.Summary = false; return nil }); err != nil {
						t.Fatal(err)
					}
				case "原卡已回答":
					questionResolved(t, e, j, "card")
				}
				return json.RawMessage(`{"questions":[{"text":"待回答"}]}`), nil
			})
			if action == "原卡已回答" {
				if ok || n.State != "withdrawn" {
					t.Fatalf("原卡已回答仍在发送：%+v", n)
				}
			} else if !ok || len(n.Notice.QuestionBodies) != 0 || len(n.Notice.Questions) != 0 {
				t.Fatalf("仅状态模式泄露正文或索引：%+v", n)
			}
		})
	}
}

// questionResolved 模拟 T3 用户在原会话回答指定卡片的事件。
func questionResolved(t *testing.T, e *Engine, j Job, id string) {
	t.Helper()
	event := t3.Event{Name: "thread.input_resolved", EventID: "resolved-" + id}
	event.Data.ThreadID, event.Data.RunID, event.Data.RequestID = j.Binding.ThreadID, j.Binding.RunID, id
	if err := e.record("question-stream", "event", event); err != nil {
		t.Fatal(err)
	}
}

// TestLegacyQuestionNotice 恢复旧去重键，并验证终态清理移除原卡正文。
func TestLegacyQuestionNotice(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	oldID := j.Key + "-100"
	if err := e.DB.Update(func(tx *store.Tx) error {
		j.State, j.Waiting, j.Questions = "waiting", 100, []string{"legacy"}
		tx.Put("operations", j.Key, j)
		tx.Put("outbox", oldID, delivery.Entry{Notice: delivery.Notice{
			Schema: "bridge.notice.v1", ID: oldID, Ref: j.Ref, Revision: j.Revision, Kind: "waiting", Questions: j.Questions,
		}, Route: j.Route, State: "pending"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	n, ok := restarted.take(context.Background(), "test", 101, func(context.Context, t3.Binding, string) (json.RawMessage, error) {
		t.Fatal("旧通知应能只用已有索引发送")
		return nil, nil
	})
	if !ok || n.Notice.ID != oldID || len(n.Notice.Questions) != 1 {
		t.Fatalf("恢复旧卡索引失败：%+v", n)
	}

	if err = e.DB.Update(func(tx *store.Tx) error {
		n.State = "accepted"
		n.Notice.QuestionBodies = map[string]json.RawMessage{"legacy": json.RawMessage(`{"text":"到期内容"}`)}
		tx.Put("outbox", n.Notice.ID, n)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	saveResult(t, e, j.Key, t3.Result{State: "completed", ResultRun: "r"}, 102)
	if err = e.Withdraw(j.Key); err != nil {
		t.Fatal(err)
	}
	if err = e.Clean(time.Now(), true); err != nil {
		t.Fatal(err)
	}
	s, err := e.Status()
	if err != nil || len(s.Notices) != 2 || s.Notices[0].Notice.ID != oldID ||
		len(s.Notices[0].Notice.Questions)+len(s.Notices[0].Notice.QuestionBodies) != 0 {
		t.Fatalf("到期正文没有清理或丢失旧投递标识：%+v，%v", s.Notices, err)
	}
	// 过期后通过连接器实际使用的接口回查，仍能按环境、会话、轮次找回 T3 原文。
	out, err := restarted.Call("task_get", Input{Ref: j.Ref, Revision: j.Revision})
	v, ok := out.(View)
	if err != nil || !ok || v.Summary != "" || len(v.Questions) != 0 || v.Thread != j.Binding.ThreadID ||
		v.Environment != j.Binding.EnvironmentID || v.Run != j.Binding.RunID || v.Link != j.Binding.Link {
		t.Fatalf("清理后无法准确定位原会话：%+v，%v", out, err)
	}
}

// TestQuestionReadDuringReplacement 验证读卡期间换题时只把仍有效的共享请求带给新卡。
func TestQuestionReadDuringReplacement(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	ctx := context.Background()
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"shared", "removed"}}, 100)
	var reads []string
	read := func(_ context.Context, _ t3.Binding, id string) (json.RawMessage, error) {
		reads = append(reads, id)
		if id == "shared" {
			saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"shared", "new"}}, 100)
		}
		return json.Marshal(map[string]string{"requestId": id})
	}
	if n, ok := e.take(ctx, "test", 100, read); ok {
		t.Fatalf("已经换题仍认领了原通知：%+v", n)
	}
	n, ok := e.take(ctx, "test", 100, read)
	if !ok || len(n.Notice.QuestionBodies) != 2 || len(n.Notice.QuestionBodies["removed"]) != 0 ||
		!reflect.DeepEqual(reads, []string{"shared", "removed", "new"}) {
		t.Fatalf("共享请求被重复读取或已经替换的请求仍在正文：%+v，%v", n, reads)
	}
}

// TestQuestionResolvedDuringCheck 防止状态查询的旧回执在解决事件之后重新入队。
func TestQuestionResolvedDuringCheck(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	b := resolvingQuestion{fixture: fixture{t, ""}, beforeResult: func() {
		questionResolved(t, e, j, "card")
	}}
	e.work(context.Background(), b, j)
	s, err := e.Status()
	if err != nil || len(s.Notices) != 0 || len(s.Jobs) != 1 || s.Jobs[0].Next != 0 {
		t.Fatalf("过期回执重新入队或丢失后续核对：%+v，%v", s, err)
	}
}

type resolvingQuestion struct {
	fixture
	resultRun    string
	beforeResult func()
}

// Resolve 模拟等待状态返回前收到已经回答问题的事件。
func (b resolvingQuestion) Resolve(context.Context, t3.Binding) (t3.Result, error) {
	b.beforeResult()
	return t3.Result{State: "waiting", ResultRun: b.resultRun, Questions: []string{"card"}}, nil
}

// TestQuestionEventDuringRunningCheck 旧的运行中回执不能覆盖新到的提问事件。
func TestQuestionEventDuringRunningCheck(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	b := runningCheck{fixture: fixture{t, ""}, onRead: func() {
		event := t3.Event{Name: "thread.needs_input", EventID: "needs-input"}
		event.Data.ThreadID, event.Data.RunID = j.Binding.ThreadID, j.Binding.RunID
		if err := e.record("question-stream", "event", event); err != nil {
			t.Fatal(err)
		}
	}}
	e.work(context.Background(), b, j)
	if _, ok := e.claim(nil, true); !ok {
		t.Fatal("旧状态覆盖了新事件的即时核对")
	}
}

type runningCheck struct {
	fixture
	onRead func()
}

// Resolve 在返回旧运行状态之前注入真实的事件处理路径。
func (b runningCheck) Resolve(context.Context, t3.Binding) (t3.Result, error) {
	b.onRead()
	return t3.Result{State: "running"}, nil
}

// TestResolvedAfterRunRestart T3 实际承接原消息的轮次也能撤回该问题。
func TestResolvedAfterRunRestart(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	saveResult(t, e, j.Key, t3.Result{State: "waiting", ResultRun: "resumed", Questions: []string{"a"}}, 100)
	j.Binding.RunID = "resumed"
	questionResolved(t, e, j, "a")
	if _, ok := e.take(context.Background(), "test", 101, nil); ok {
		t.Fatal("承接轮次已答，原卡仍被认领")
	}
}

// TestPartialResolutionDuringRead 部分问题在读卡时解决，下次核对必须复用未解决问题的正文。
func TestPartialResolutionDuringRead(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"a", "b"}}, 100)
	reads := 0
	read := func(_ context.Context, _ t3.Binding, id string) (json.RawMessage, error) {
		reads++
		if id == "a" {
			questionResolved(t, e, j, "a")
		}
		return json.Marshal(map[string]string{"requestId": id})
	}
	if _, ok := e.take(context.Background(), "test", 101, read); ok {
		t.Fatal("已撤回的组合不应发送")
	}
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"b"}}, 102)
	n, ok := e.take(context.Background(), "test", 103, read)
	if !ok || reads != 2 || len(n.Notice.QuestionBodies["b"]) == 0 {
		t.Fatal("剩余问题应只读一次", reads)
	}
}

// TestSlowFirstCard 后面的题也有补读机会，整批耗时不随题目数量倍增。
func TestSlowFirstCard(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"slow", "fast"}}, 100)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	n, ok := e.take(ctx, "test", 101, func(c context.Context, _ t3.Binding, id string) (json.RawMessage, error) {
		if id == "slow" {
			<-c.Done()
			return nil, c.Err()
		}
		return json.Marshal(map[string]string{"requestId": id})
	})
	if !ok || len(n.Notice.QuestionBodies["fast"]) == 0 || len(n.Notice.Questions) != 2 {
		t.Fatal("首题超时阻挡了剩余的原文")
	}
	// 其余问题解决后出现新的组合，首轮超时的请求现在可以成功补读。
	saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"slow"}}, 102)
	n, ok = e.take(context.Background(), "test", 102, func(_ context.Context, _ t3.Binding, id string) (json.RawMessage, error) {
		return json.Marshal(map[string]string{"requestId": id})
	})
	if !ok || len(n.Notice.QuestionBodies["slow"]) == 0 {
		t.Fatal("先前超时的问题在新组合中被当作已有正文")
	}
}

// resolvingTransport 在 HTTP 请求在途时触发原卡解答，避免在测试中联系真实 Webhook。
type resolvingTransport struct {
	onPost func()
	status int
}

// RoundTrip 返回明确拒收的响应，仅用来验证第二次发送时机。
func (r resolvingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.onPost()
	return &http.Response{StatusCode: r.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
}

// TestResolvedBeforeHTTPRetry 先答题后收到明确拒收时，索引回退和延后重试都应停止。
func TestResolvedBeforeHTTPRetry(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	for _, status := range []int{413, 429} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e, _ := testEngine(t)
			j := questionJob(t, e)
			ctx := context.Background()
			saveResult(t, e, j.Key, t3.Result{State: "waiting", Questions: []string{"card"}}, 100)
			n, ok := e.take(ctx, "test", 100, nil)
			if !ok {
				t.Fatal("新问题未入队")
			}
			r := delivery.Route{URL: "https://api2.cursor.sh/automations/webhook/test", Secret: "example", ID: "test"}
			calls := 0
			http.DefaultTransport = resolvingTransport{status: status, onPost: func() {
				calls++
				questionResolved(t, e, j, "card")
			}}
			if err := e.sendNotice(ctx, r, n, 100); err != nil {
				t.Fatal(err)
			}
			if _, retry := e.take(ctx, "test", 1000, nil); calls != 1 || retry {
				t.Fatalf("答复后仍然回退或重试：请求次数 %d，重试 %t", calls, retry)
			}
		})
	}
}

// TestFirstRestartResultRacesWithAnswer 源轮次首次得知重启时，不能丢掉实际轮次刚到达的答复。
func TestFirstRestartResultRacesWithAnswer(t *testing.T) {
	e, _ := testEngine(t)
	j := questionJob(t, e)
	b := resolvingQuestion{fixture: fixture{t, ""}, resultRun: "resumed", beforeResult: func() {
		actual := j
		actual.Binding.RunID = "resumed"
		questionResolved(t, e, actual, "card")
	}}
	e.work(context.Background(), b, j)
	if n, ok := e.take(context.Background(), "test", 100, nil); ok {
		t.Fatal("首次承接期间已回答仍在待发", n.Notice.Questions)
	}
	if _, ok := e.claim(nil, true); !ok {
		t.Fatal("承接关系未知时应立即复核")
	}
}
