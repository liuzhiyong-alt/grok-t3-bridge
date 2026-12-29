package bot

import (
	"strings"
	"testing"
)

// TestPortableSkill 确保复制出的私人 Skill 包含工作位置、模型参数和双向答卡规则。
func TestPortableSkill(t *testing.T) {
	s, err := Text("skill")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"t3_thread_send", "mode=auto", "*-project-map", "*-progect-map", "scratch=true", "workspace_prepare", "reasoningEffort", "t3_pending_request", "task_unwatch"} {
		if !strings.Contains(s, key) {
			t.Error("缺少必要内容", key)
		}
	}
	for _, name := range []string{"routine", "memory"} {
		if txt, err := Text(name); err != nil || len(txt) == 0 {
			t.Fatal(name, err)
		}
	}
}
