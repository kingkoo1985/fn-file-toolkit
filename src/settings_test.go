package main

// 配置记忆（settings.json）链路测试：PUT 保存归档配置 → GET 回读、非法值 400、
// 只更新 organize 键不动其它模块、execute 启动时后端兜底写入。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestOrganizeSettingsPersistence 配置记忆全链路。
func TestOrganizeSettingsPersistence(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())

	// 预置含其它模块键的 settings.json：PUT 只更新 organize，不误删别的模块
	if err := os.WriteFile(settingsPath(), []byte(`{"other": {"a": 1}}`), 0o644); err != nil {
		t.Fatalf("预置 settings.json 失败: %v", err)
	}

	// 非法值拒绝：前缀含分隔符 / 模板白名单外
	if resp, _ := organizeReq(t, s, http.MethodPut, "/api/settings/organize", organizeSettings{Prefix: "a/b", Template: "month"}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("带分隔符前缀状态码 = %d, want 400", resp.StatusCode)
	}
	if resp, _ := organizeReq(t, s, http.MethodPut, "/api/settings/organize", organizeSettings{Prefix: "MM", Template: "week"}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("非法模板状态码 = %d, want 400", resp.StatusCode)
	}

	// 正常保存：GET /api/settings 回读 organize 键，other 键保留
	put := organizeSettings{Prefix: "MM", Template: "day", Recursive: false, Signals: organizeSignals{Exif: true, Mtime: true}}
	if resp, m := organizeReq(t, s, http.MethodPut, "/api/settings/organize", put); resp.StatusCode != http.StatusOK || m["saved"] != true {
		t.Fatalf("PUT 状态码 = %d resp = %v, want 200 saved=true", resp.StatusCode, m)
	}
	resp, m := organizeReq(t, s, http.MethodGet, "/api/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/settings 状态码 = %d, want 200", resp.StatusCode)
	}
	org := jsonMap(m["organize"])
	if org == nil || org["prefix"] != "MM" || org["template"] != "day" || org["recursive"] != false {
		t.Errorf("回读 organize = %v, want prefix=MM template=day recursive=false", org)
	}
	if sig := jsonMap(org["signals"]); sig == nil || sig["exif"] != true || sig["mtime"] != true {
		t.Errorf("回读 signals = %v, want exif=true mtime=true", sig)
	}
	if _, ok := m["other"]; !ok {
		t.Errorf("PUT 后其它模块键被误删: %v", m)
	}

	// execute 启动兜底写入：前端未保存时（如改完前缀直接归档），后端把本次配置落盘
	writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202", resp.StatusCode)
	}
	pollOrganizeStatus(t, s, "done")
	rawOrg, hasOrg := readSettingsFile()["organize"]
	if !hasOrg {
		t.Fatalf("execute 后 settings.json 缺少 organize 键: %v", readSettingsFile())
	}
	if err := json.Unmarshal(rawOrg, &org); err != nil {
		t.Fatalf("organize 键解析失败: %v", err)
	}
	if org["prefix"] != "KK" || org["template"] != "month" || org["recursive"] != true {
		t.Errorf("execute 后 organize = %v, want prefix=KK template=month recursive=true", org)
	}
}
