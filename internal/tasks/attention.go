package tasks

import (
	"strings"
	"time"
)

// updatedAt 只表示本机记录更新时间，旧记录缺时间时不猜测。
func (j Job) updatedAt() string {
	if j.Updated == 0 {
		return ""
	}
	return time.Unix(j.Updated, 0).UTC().Format(time.RFC3339)
}

// source 兼容旧版记录，无法识别的来源不能当作主动派单。
func (j Job) source() string {
	switch j.Source {
	case "bridge", "manual", "observed":
		return j.Source
	default:
		return "unknown"
	}
}

// attention 在裁剪正文前按原轮计算。仅状态与已清理记录均不推断正文。
func (j Job) attention(c Config) []string {
	var hints []string
	if j.HistoryGap {
		hints = append(hints, "history_gap")
	}
	if j.State == "review" {
		hints = append(hints, "needs_check")
	}
	// 旧版不能区分策略隐藏和缺文，工作区准备也不要求助手文本。
	if j.State == "completed" && j.source() != "unknown" && !j.PrepareOnly && j.ResultRun != "" && j.Allowed && c.Summary && strings.TrimSpace(j.Summary) == "" {
		hints = append(hints, "no_result_text")
	}
	return hints
}
