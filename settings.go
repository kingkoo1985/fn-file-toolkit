package main

// 应用配置存储（settings.json）：{"模块名": {...}} 的通用键值配置，跨会话记忆各面板的用户设置。
// 当前仅 organize 归档模块使用（前端配置变化即保存 + execute 启动时后端兜底写入），后期其它模块按同样方式追加自己的键。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// settingsMu 串行化 settings.json 的读改写（多请求并发更新不同模块键也不丢彼此）。
var settingsMu sync.Mutex

func settingsPath() string { return filepath.Join(pkgVar, "settings.json") }

// readSettingsFile 读整份 settings.json：文件不存在或损坏返回空 map——配置记忆是锦上添花，
// 不因配置文件损坏炸端点（静默回落默认值，损坏现场留给人工排查）。
func readSettingsFile() map[string]json.RawMessage {
	data, err := os.ReadFile(settingsPath())
	if err != nil {
		return map[string]json.RawMessage{}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return map[string]json.RawMessage{}
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	return m
}

// writeSettingsModule 原子更新单个模块键：临时文件 + rename 转正（绝不 O_TRUNC 直写，防写一半丢全部模块的配置）。
func writeSettingsModule(module string, src any) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	all := readSettingsFile()
	raw, err := json.Marshal(src)
	if err != nil {
		return err
	}
	all[module] = raw
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(pkgVar, 0o755); err != nil {
		return err
	}
	tmp := settingsPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, settingsPath())
}

// organizeSettings 归档面板的用户配置（settings.json 的 organize 键）：前缀/模板/递归/信号源开关/收尾开关。
type organizeSettings struct {
	Prefix         string          `json:"prefix"`
	Template       string          `json:"template"`
	Recursive      bool            `json:"recursive"`
	Signals        organizeSignals `json:"signals"`
	CleanEmptyDirs bool            `json:"clean_empty_dirs"` // 归档后清理被搬空的源目录
	MergeSmallDirs bool            `json:"merge_small_dirs"` // 归档后并小目录
	SmallDirMin    int             `json:"small_dir_min"`    // 小目录最小值（<=0 由执行端按默认 10 处理）
}

// saveOrganizeSettingsLogged 把归档配置落盘（execute 启动路径的后端兜底写入），失败只记日志不阻断归档。
func saveOrganizeSettingsLogged(s organizeSettings) {
	if err := writeSettingsModule("organize", s); err != nil {
		logf("organize settings write error error=%s", err)
	}
}

// apiSettingsGet 读整份 settings.json（不存在返回 {}），前端按模块键取用。
func (s *server) apiSettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, err := currentUID(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	settingsMu.Lock()
	all := readSettingsFile()
	settingsMu.Unlock()
	writeJSON(w, http.StatusOK, all)
}

// apiOrganizeSettingsPut 保存归档面板配置（settings.json 的 organize 键）。校验与 execute 同口径：
// 前缀含路径分隔符/\x1f 拒绝、模板限 year|month|day，防脏配置在下次进入时把表单恢复坏。
func (s *server) apiOrganizeSettingsPut(w http.ResponseWriter, r *http.Request) {
	if _, err := currentUID(r); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req organizeSettings
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.ContainsAny(req.Prefix, "/\\"+organizeSep) {
		writeError(w, http.StatusBadRequest, "前缀不能包含路径分隔符或 \\x1f")
		return
	}
	switch req.Template {
	case "year", "month", "day":
	default:
		writeError(w, http.StatusBadRequest, "模板只能是 year / month / day")
		return
	}
	if req.SmallDirMin < 0 || req.SmallDirMin > 100000 {
		writeError(w, http.StatusBadRequest, "小目录最小值须在 0-100000 之间")
		return
	}
	if err := writeSettingsModule("organize", req); err != nil {
		writeError(w, http.StatusInternalServerError, "保存配置失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true})
}
