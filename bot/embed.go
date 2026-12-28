// Package bot 内嵌与当前发行版匹配的连接说明。
package bot

import "embed"

// Templates 只包含本项目的连接模板。
//
//go:embed skill.md routine.md
var Templates embed.FS
