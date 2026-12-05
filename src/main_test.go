package main

import "testing"

// TestRenderPattern 验证剧集命名模板变量展开：任意位数补零、无补零形式与扩展名。
func TestRenderPattern(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		want    string
	}{
		{"两位补零", "{series_name}.S{season:02d}E{episode:02d}.{ext}", "归队.S01E05.mp4"},
		{"三位补零", "{series_name}.S{season:02d}E{episode:03d}.{ext}", "归队.S01E005.mp4"},
		{"season三位补零", "{series_name}.S{season:03d}E{episode:02d}.{ext}", "归队.S001E05.mp4"},
		{"四位补零", "{series_name}.E{episode:04d}.{ext}", "归队.E0005.mp4"},
		{"无补零", "{series_name} 第{episode}集.{ext}", "归队 第5集.mp4"},
		{"括号序号", "{series_name}[{episode:02d}].{ext}", "归队[05].mp4"},
		{"非法位数原样保留", "{series_name}.E{episode:0dd}.{ext}", "归队.E{episode:0dd}.mp4"},
	}
	for _, c := range cases {
		if got := renderPattern(c.pattern, "归队", 1, 5, "mp4"); got != c.want {
			t.Errorf("%s: renderPattern(%q) = %q, want %q", c.name, c.pattern, got, c.want)
		}
	}
}
