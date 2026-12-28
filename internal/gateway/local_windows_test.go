package gateway

import "testing"

// TestWindowsPipe 在真实 Windows 命名管道验证账户内的双向通信。
func TestWindowsPipe(t *testing.T) {
	if err := Serve(t.Context(), func() {}, func(c Call) Reply { return Reply{Value: c.Name} }, nil); err != nil {
		t.Fatal(err)
	}
	if result := Forward(Call{Name: "task_list"}); result.Value != "task_list" {
		t.Fatal(result.Error)
	}
}
