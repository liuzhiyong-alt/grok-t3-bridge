// Package bot 内嵌与当前发行版匹配的连接说明。
package bot

import (
	"embed"
	"strings"
)

// Templates 只包含本项目的连接模板。
//
//go:embed *.md references/*.md
var Templates embed.FS

// Text 仅为私人 Skill 合并工作区和模型规则，其余模板按各自的使用位置独立提供。
func Text(name string) (string, error) {
	files := []string{name + ".md"}
	switch name {
	case "tutu-stack":
		files = []string{"references/tutu-stack.md"}
	case "skill":
		files = append(files, "references/workspace.md", "references/models.md")
	}
	var parts []string
	for _, file := range files {
		data, err := Templates.ReadFile(file)
		if err != nil {
			return "", err
		}
		parts = append(parts, string(data))
	}
	return strings.Join(parts, "\n"), nil
}
