package codearts

import "testing"

// TestMapEffort 思考档位归一：上游只认 low/high/max，其余按就近映射或丢弃。
// 判据层级见 effort.go 头注释（三档=实测；映射值=本工具决定）。
func TestMapEffort(t *testing.T) {
	cases := []struct{ in, want string }{
		// 恒等三档
		{"low", "low"},
		{"high", "high"},
		{"max", "max"},
		// 就近映射
		{"medium", "high"},
		{"minimal", "low"},
		{"xhigh", "max"},
		// 大小写/空白宽松归一
		{"HIGH", "high"},
		{" High ", "high"},
		{"\tLow\n", "low"},
		// 丢弃：off/none/未知/空
		{"off", ""},
		{"none", ""},
		{"turbo", ""},
		{"", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := mapEffort(tc.in); got != tc.want {
			t.Errorf("mapEffort(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
