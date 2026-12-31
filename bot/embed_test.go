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
	for _, key := range []string{
		"t3_thread_send", "mode=auto", "*-project-map", "*-progect-map", "scratch=true", "workspace_prepare", "reasoningEffort",
		"t3_pending_request", "task_unwatch", "只准备本地", "worktrees", "t3_project_read", "t3_thread_group", "notifyOnCompletion",
	} {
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

// TestSeparateGuides 确保个人资料、技能描述和按需查阅的指南可独立复制。
func TestSeparateGuides(t *testing.T) {
	skill, err := Text("skill")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"chief", "description", "tutu-stack"} {
		text, err := Text(name)
		if err != nil || strings.TrimSpace(text) == "" {
			t.Fatalf("缺少独立模板 %s: %v", name, err)
		}
		if strings.Contains(skill, strings.TrimSpace(text)) {
			t.Errorf("不应把 %s 拼入协作正文", name)
		}
	}
	guide, _ := Text("tutu-stack")
	source, err := Templates.ReadFile("references/tutu-stack.md")
	if err != nil || guide != string(source) {
		t.Fatal("独立参考资料与上传文件不一致")
	}
}
