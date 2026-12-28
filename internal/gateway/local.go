package gateway

import (
	"context"
	"encoding/json"
	"net"
	"time"
)

type Call struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type Reply struct {
	Value        any             `json:",omitempty"`
	Error        string          `json:",omitempty"`
	Result       json.RawMessage `json:",omitempty"`
	RPCError     json.RawMessage `json:",omitempty"`
	Notification json.RawMessage `json:",omitempty"`
}

type localRequest struct {
	Call
	Bridge *Call           `json:"bridge,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

type localHandler struct {
	show   func()
	bridge func(Call) Reply
	native func(context.Context, string, json.RawMessage) Reply
}

type localNotificationKey struct{}

// Serve 仅允许当前用户通过本机通道操作，保留旧版唤起入口。
func Serve(ctx context.Context, show func(), bridge func(Call) Reply, native func(context.Context, string, json.RawMessage) Reply) error {
	l, err := listen()
	if err != nil {
		return err
	}
	h := localHandler{show: show, bridge: bridge, native: native}
	go func() {
		defer l.Close()
		stop := context.AfterFunc(ctx, func() { _ = l.Close() })
		defer stop()
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go h.serve(ctx, conn)
		}
	}()
	return nil
}

// serve 用一条连接承载一个本机请求，以及该请求在执行期间产生的通知。
func (h localHandler) serve(parent context.Context, conn net.Conn) {
	defer conn.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	dec := json.NewDecoder(conn)
	var req localRequest
	if dec.Decode(&req) != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	// 请求只占一帧。连接器取消或退出时关闭连接，唤醒正在等待的原生 HTTP 调用。
	go func() {
		var unused [1]byte
		_, _ = conn.Read(unused[:])
		cancel()
	}()

	enc := json.NewEncoder(conn)
	ctx = context.WithValue(ctx, localNotificationKey{}, func(raw json.RawMessage) error {
		return enc.Encode(Reply{Notification: raw})
	})
	_ = enc.Encode(h.handle(ctx, req))
}

// handle 以本机信封区分原生方法、Bridge 工具和旧版控制动作。
func (h localHandler) handle(ctx context.Context, req localRequest) Reply {
	switch {
	case req.Method != "" && req.Bridge == nil && req.Name == "":
		return h.native(ctx, req.Method, req.Params)
	case req.Bridge != nil && req.Method == "" && req.Name == "":
		return h.bridge(*req.Bridge)
	case req.Method == "" && req.Bridge == nil && req.Name == "show":
		h.show()
		return Reply{Value: true}
	case req.Method == "" && req.Bridge == nil && req.Name != "":
		// 现有连接器仍可调用 Bridge 工具。
		return h.bridge(req.Call)
	default:
		return Reply{Error: "无效的本机请求"}
	}
}

// Notify 转发当前原生请求产生的通知，调用方应按收到的顺序发送。
func Notify(ctx context.Context, raw json.RawMessage) error {
	if notify, ok := ctx.Value(localNotificationKey{}).(func(json.RawMessage) error); ok {
		return notify(raw)
	}
	return nil
}

// Forward 保留原有本机启动器与旧版协议的调用方式。
func Forward(c Call) Reply {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	return exchange(ctx, dial, c, nil)
}

// exchange 把取消传到本机连接，并连续读通知直到收到最终回执。
func exchange(ctx context.Context, connect func() (net.Conn, error), req any, notify func(json.RawMessage) error) Reply {
	if err := ctx.Err(); err != nil {
		return Reply{Error: err.Error()}
	}
	conn, err := connect()
	if err != nil {
		return Reply{Error: "Bridge 未运行，请打开应用"}
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := ctx.Err(); err != nil {
		return Reply{Error: err.Error()}
	}

	failure := Reply{Error: "本机连接中断，结果未知。请用原请求号向 Bridge 或 T3 核对。"}
	if json.NewEncoder(conn).Encode(req) != nil {
		return failure
	}
	dec := json.NewDecoder(conn)
	for {
		var reply Reply
		if dec.Decode(&reply) != nil {
			return failure
		}
		if len(reply.Notification) == 0 {
			return reply
		}
		if notify != nil && notify(reply.Notification) != nil {
			return failure
		}
	}
}
