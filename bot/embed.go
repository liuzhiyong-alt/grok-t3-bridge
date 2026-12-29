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

// Text 把协作规则和参考资料合并为可以直接粘贴到私人 Skill 的正文。
func Text(name string) (string, error) {
	files := []string{name + ".md"}
	if name == "skill" {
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
