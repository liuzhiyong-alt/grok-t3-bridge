package gateway

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestMCP 保证协议通知静默，未声明工具不会触发后台调用。
func TestMCP(t *testing.T) {
	var b bytes.Buffer
	err := Stdio(strings.NewReader(`{"id":1,"method":"initialize","params":{}}
{"method":"notifications/initialized"}
{"id":2,"method":"tools/list"}
{"id":3,"method":"tools/call","params":{"name":"show"}}
`), &b)
	if err != nil || bytes.Count(b.Bytes(), []byte("\n")) != 3 {
		t.Fatal(err)
	}
	d := json.NewDecoder(&b)
	for i := 1; i <= 3; i++ {
		var msg struct {
			ID     int
			Result struct{ Tools []obj }
			Error  any
		}
		if d.Decode(&msg) != nil || msg.ID != i || i == 2 && len(msg.Result.Tools) != 5 || i == 3 && msg.Error == nil {
			t.Fatal(i)
		}
	}
}
