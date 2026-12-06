// 文件管家服务（fnOS 统一网关模式，Go 单二进制实现）。
//
// 监听 ${TRIM_APPDEST}/app.sock，由 fnOS 统一网关（gatewayPrefix=/app/fn-file-toolkit）转发请求。
// 网关已完成 NAS 登录态校验并注入用户身份 Header（X-Trim-Userid / X-Trim-Isadmin / X-Trim-Username）。
//
// 安全模型：进程以专属用户 fn-file-toolkit 运行（run-as=package，不再依赖 root），对用户目录的
// 访问权来自系统选择器授权（前端 pickUserFile 选择即授权，系统给应用用户授予所选目录子树的读写 ACL）。
// 在此之上，每次敏感操作前仍通过开放 API trim.file.checkUserACL 按「当前登录用户 uid」校验目标路径
// 权限（读目录需 readable，改名需 writable），不通过即拒绝，防止 NAS 用户 A 越权修改用户 B 的文件。
// 开放 API 经 Unix Socket /var/run/trim_open_gateway_apiscope.socket 调用，token 从环境变量
// TRIM_API_TOKEN 读取（系统注入，不落盘）。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	gatewayPrefix    = "/app/fn-file-toolkit"
	apiScopeSocket   = "/var/run/trim_open_gateway_apiscope.socket"
	appName          = "fn-file-toolkit"
	historyLimit     = 50
	maxBodySize      = 10 << 20 // 10 MiB
	historyFileName  = "rename_history.json"
	allowNoACLEnvKey = "TOOLBOX_ALLOW_NO_ACL" // 开发环境兜底：显式设置 1 可跳过 ACL 校验（NAS 上不设置）
)

var (
	appDest  = envOr("TRIM_APPDEST", exeDir())
	pkgVar   = envOr("TRIM_PKGVAR", appDest)
	wwwDir   = filepath.Join(appDest, "www")
	sockPath = filepath.Join(appDest, "app.sock")
	apiToken = os.Getenv("TRIM_API_TOKEN")

	historyMu sync.Mutex
	logger    = log.New(os.Stdout, "", log.LstdFlags)
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

func logf(format string, args ...any) { logger.Printf(format, args...) }

// ---------- 开放 API 客户端 ----------

type aclResult struct {
	Readable  bool `json:"readable"`
	Writable  bool `json:"writable"`
	Deletable bool `json:"deletable"`
}

// checkUserACL 调用 trim.file.checkUserACL 检查用户对路径的权限；调用失败返回 error（调用方应拒绝操作）。
func checkUserACL(ctx context.Context, uid int, path string) (*aclResult, error) {
	if apiToken == "" {
		if os.Getenv(allowNoACLEnvKey) == "1" {
			logf("ACL check skipped (no token, %s=1) path=%s", allowNoACLEnvKey, path)
			return &aclResult{Readable: true, Writable: true, Deletable: true}, nil
		}
		return nil, errors.New("缺少 TRIM_API_TOKEN，无法校验权限")
	}
	body, err := json.Marshal(map[string]any{
		"reqId":   fmt.Sprintf("%d", time.Now().UnixNano()%1e9),
		"req":     "trim.file.checkUserACL",
		"appName": appName,
		"data":    map[string]any{"uid": uid, "path": path},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/api/v1/trimapp", strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiToken)
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", apiScopeSocket)
	}}, Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("checkUserACL 请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data []struct {
			Path      string `json:"path"`
			Readable  bool   `json:"readable"`
			Writable  bool   `json:"writable"`
			Deletable bool   `json:"deletable"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("checkUserACL 响应解析失败: %w", err)
	}
	if payload.Code != 0 {
		return nil, fmt.Errorf("checkUserACL 业务失败 code=%d msg=%s", payload.Code, payload.Msg)
	}
	if len(payload.Data) == 0 {
		return nil, errors.New("checkUserACL 返回空结果")
	}
	d := payload.Data[0]
	return &aclResult{Readable: d.Readable, Writable: d.Writable, Deletable: d.Deletable}, nil
}

// ---------- 撤销历史 ----------

type historyPair struct {
	OriginalPath string `json:"original_path"`
	NewPath      string `json:"new_path"`
}

type historyEntry struct {
	OperationID string        `json:"operation_id"`
	RenamedAt   string        `json:"renamed_at"`
	UID         int           `json:"uid"`
	Username    string        `json:"username"`
	FileCount   int           `json:"file_count"`
	Files       []historyPair `json:"files"`
}

func historyPath() string { return filepath.Join(pkgVar, historyFileName) }

func loadHistory() []historyEntry {
	historyMu.Lock()
	defer historyMu.Unlock()
	raw, err := os.ReadFile(historyPath())
	if err != nil {
		return nil
	}
	var h []historyEntry
	if err := json.Unmarshal(raw, &h); err != nil {
		logf("loadHistory unmarshal error=%s", err)
		return nil
	}
	return h
}

func saveHistory(h []historyEntry) {
	historyMu.Lock()
	defer historyMu.Unlock()
	if len(h) > historyLimit {
		h = h[:historyLimit]
	}
	raw, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(pkgVar, 0o755); err != nil {
		return
	}
	if err := os.WriteFile(historyPath(), raw, 0o644); err != nil {
		logf("saveHistory write error=%s", err)
	}
}

// ---------- 重命名模板引擎 ----------

var episodePatterns = []*regexp.Regexp{
	regexp.MustCompile(`[Ss]\d{1,2}[Ee][Pp]?(\d{1,3})`),
	regexp.MustCompile(`第\s*(\d{1,3})\s*[集话話]`),
	regexp.MustCompile(`[Ee][Pp]?\.?(\d{1,3})`),
	regexp.MustCompile(`[\[\s\-_](\d{2,3})[\]\s\-_]`),
	regexp.MustCompile(`^(\d{1,3})[\s\-_.]`),
}

// detectEpisode 从原文件名中智能识别集数。
func detectEpisode(name string) (int, bool) {
	for _, pat := range episodePatterns {
		if m := pat.FindStringSubmatch(name); m != nil {
			var n int
			if _, err := fmt.Sscanf(m[1], "%d", &n); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// naturalLess 实现 1,2,10 自然排序（按数字段/文本段交错比较）。
func naturalLess(a, b string) bool {
	sa, sb := splitNatural(strings.ToLower(a)), splitNatural(strings.ToLower(b))
	for i := 0; i < len(sa) && i < len(sb); i++ {
		if sa[i] != sb[i] {
			return sa[i] < sb[i]
		}
	}
	return len(sa) < len(sb)
}

// splitNatural 把文件名拆成交错的数字段（已转数值，去掉前导零）与文本段。
func splitNatural(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		j := i
		isDigit := s[i] >= '0' && s[i] <= '9'
		for j < len(s) && ((s[j] >= '0' && s[j] <= '9') == isDigit) {
			j++
		}
		seg := s[i:j]
		if isDigit {
			seg = strings.TrimLeft(seg, "0")
			if seg == "" {
				seg = "0"
			}
		}
		out = append(out, seg)
		i = j
	}
	return out
}

// paddedVarRe 匹配 {season:0Nd} / {episode:0Nd} 形式的补零变量（N 为任意位数，如 02d、03d）。
var paddedVarRe = regexp.MustCompile(`\{(season|episode):0(\d+)d\}`)

// renderPattern 展开剧集命名模板变量，补零位数由模板指定（{season:02d}、{episode:03d} 等）。
func renderPattern(pattern, seriesName string, season, episode int, ext string) string {
	values := map[string]int{"season": season, "episode": episode}
	s := paddedVarRe.ReplaceAllStringFunc(pattern, func(m string) string {
		g := paddedVarRe.FindStringSubmatch(m)
		width, err := strconv.Atoi(g[2])
		if err != nil || width < 1 || width > 9 {
			return m
		}
		return fmt.Sprintf("%0*d", width, values[g[1]])
	})
	r := strings.NewReplacer(
		"{series_name}", seriesName,
		"{season}", fmt.Sprintf("%d", season),
		"{episode}", fmt.Sprintf("%d", episode),
		"{ext}", ext,
	)
	return r.Replace(s)
}

type renameTemplate struct {
	Mode              string `json:"mode"`
	SeriesName        string `json:"series_name"`
	Season            int    `json:"season"`
	StartEpisode      int    `json:"start_episode"`
	Pattern           string `json:"pattern"`
	CustomPattern     string `json:"customPattern"`
	AutoDetect        bool   `json:"auto_detect"`
	Prefix            string `json:"prefix"`
	Suffix            string `json:"suffix"`
	ReplaceFrom       string `json:"replace_from"`
	ReplaceTo         string `json:"replace_to"`
	Numbering         bool   `json:"numbering"`
	NumberingStart    int    `json:"numbering_start"`
	NumberingDigits   int    `json:"numbering_digits"`
	NumberingPosition string `json:"numbering_position"`
}

var illegalNameRe = regexp.MustCompile(`[\\/:*?"<>|]`)

// applyTemplate 对单个文件应用模板，返回新文件名与是否改名。
func applyTemplate(filePath string, t renameTemplate, episodeSeq int) (string, bool) {
	original := filepath.Base(filePath)
	stem := strings.TrimSuffix(original, filepath.Ext(original))
	ext := strings.TrimPrefix(filepath.Ext(original), ".")
	switch t.Mode {
	case "series":
		seriesName := strings.TrimSpace(t.SeriesName)
		season := t.Season
		if season < 1 {
			season = 1
		}
		pattern := t.Pattern
		if pattern == "" || pattern == "custom" {
			pattern = t.CustomPattern
		}
		if pattern == "" {
			pattern = "{series_name}.S{season:02d}E{episode:03d}.{ext}"
		}
		episode := 0
		if t.AutoDetect {
			if n, ok := detectEpisode(original); ok {
				episode = n
			} else {
				episode = episodeSeq
			}
		} else {
			start := t.StartEpisode
			if start < 1 {
				start = 1
			}
			episode = start + episodeSeq - 1
		}
		return renderPattern(pattern, seriesName, season, episode, ext), true
	case "replace":
		newName := strings.ReplaceAll(stem, t.ReplaceFrom, t.ReplaceTo)
		if ext != "" {
			newName += "." + ext
		}
		return newName, newName != original
	default: // custom：前后缀 + 可选序号
		name := stem
		if t.Numbering {
			digits := t.NumberingDigits
			if digits < 1 {
				digits = 2
			}
			start := t.NumberingStart
			if start < 0 {
				start = 0
			}
			num := fmt.Sprintf("%0*d", digits, start+episodeSeq-1)
			if t.NumberingPosition == "suffix" {
				name += num
			} else {
				name = num + name
			}
		}
		name = t.Prefix + name + t.Suffix
		if ext != "" {
			name += "." + ext
		}
		return name, name != original
	}
}

type previewItem struct {
	OriginalPath string `json:"original_path"`
	OriginalName string `json:"original_name"`
	NewName      string `json:"new_name"`
	Status       string `json:"status"`
}

// buildPreview 生成预览列表：同名/冲突/非法文件名检测，同批次内新名称重复也标记冲突。
func buildPreview(files []string, t renameTemplate) []previewItem {
	seen := make(map[string]bool, len(files))
	out := make([]previewItem, 0, len(files))
	for idx, fp := range files {
		original := filepath.Base(fp)
		newName, changed := applyTemplate(fp, t, idx+1)
		status := "ok"
		switch {
		case !changed:
			status = "same"
		case illegalNameRe.MatchString(newName) || newName == "." || newName == ".." || strings.TrimSpace(newName) == "":
			status = "error"
		default:
			target := filepath.Join(filepath.Dir(fp), newName)
			if _, err := os.Lstat(target); err == nil {
				status = "conflict"
			} else if seen[newName] {
				status = "conflict"
			}
		}
		seen[newName] = true
		out = append(out, previewItem{OriginalPath: fp, OriginalName: original, NewName: newName, Status: status})
	}
	return out
}

// ---------- HTTP 层 ----------

type server struct {
	mux *http.ServeMux

	organizeMu     sync.Mutex         // 归档后台任务互斥锁：running 标志、进度与 cancel 的读写全走它
	organizeProg   organizeProgress   // 当前进度/最近一次结果（进程内，崩溃随进程消失）
	organizeCancel context.CancelFunc // 执行任务取消函数（无任务时为 nil）
	organizeOpID   string             // 当前/最近一次执行的操作 ID
}

func newServer() *server {
	s := &server{mux: http.NewServeMux()}
	s.mux.HandleFunc("/", s.handle)
	return s
}

// stripPrefix 剥离网关前缀（同时兼容无前缀直连）。
func stripPrefix(p string) string {
	if strings.HasPrefix(p, gatewayPrefix) {
		p = p[len(gatewayPrefix):]
	}
	if p == "" {
		return "/"
	}
	return p
}

// currentUID 从网关注入的身份 Header 取当前用户 uid。
// 开发态兜底（TOOLBOX_ALLOW_NO_ACL=1，与 ACL 跳过同一开关）：无网关身份时以 uid=0（匿名开发态）放行，
// 保证本地无网关环境端点可用；NAS 生产环境不设置该变量，缺身份即拒绝。
func currentUID(r *http.Request) (int, error) {
	raw := r.Header.Get("X-Trim-Userid")
	var uid int
	if _, err := fmt.Sscanf(raw, "%d", &uid); err != nil || uid <= 0 {
		if os.Getenv(allowNoACLEnvKey) == "1" {
			return 0, nil
		}
		return 0, errors.New("缺少用户身份（请从 fnOS 桌面或右键菜单进入）")
	}
	return uid, nil
}

// aclRequire 校验当前用户对路径的权限，返回错误信息（nil 表示通过）。
// checkUserACL 只查 trimacl 授权表，无显式条目的目录（用户自建目录很常见）会被判 false，
// 而 fnOS 网页端按属主实时判定可正常访问；因此校验不通过时用「路径属主==当前用户」兜底放行，与网页行为对齐。
func aclRequire(r *http.Request, path string, need string) error {
	uid, err := currentUID(r)
	if err != nil {
		return err
	}
	result, err := checkUserACL(r.Context(), uid, path)
	if err != nil {
		logf("acl path=%s error=%s", path, err)
		return errors.New("权限校验服务不可用，已拒绝操作")
	}
	needText := map[string]string{"readable": "读取", "writable": "写入"}[need]
	allowed := false
	switch need {
	case "readable":
		allowed = result.Readable
	case "writable":
		allowed = result.Writable
	}
	if !allowed && ownedByUser(path, uid) {
		return nil
	}
	if !allowed {
		return fmt.Errorf("当前用户对 %s 无 %s 权限", path, needText)
	}
	return nil
}

// accessDeniedText 降权运行（run-as=package）下的授权引导：应用用户对未经系统选择器授权的目录没有
// 访问权，根路径 stat 即报 permission denied——此时应引导用户点「选择目录」完成授权，而不是误报
// 「目录不存在」。err 不是权限问题时返回空串（调用方走原逻辑）。
func accessDeniedText(err error) string {
	if errors.Is(err, fs.ErrPermission) {
		return "文件管家还没有这个目录的访问权限：请点一次「选择目录」按钮，用系统窗口选中该目录完成授权（授权一次即可，之后直接粘贴该目录下面的路径也都能用）"
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, obj any) {
	body, err := json.Marshal(obj)
	if err != nil {
		http.Error(w, `{"error":"JSON 编码失败"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// handle 全局入口：静态文件 + API 路由，recover 兜底保证单个请求异常不影响服务。
func (s *server) handle(w http.ResponseWriter, r *http.Request) {
	logf("request method=%s path=%s query=%s", r.Method, r.URL.Path, r.URL.RawQuery)
	defer func() {
		if rec := recover(); rec != nil {
			logf("panic path=%s error=%v", r.URL.Path, rec)
			writeError(w, http.StatusInternalServerError, fmt.Sprintf("服务内部错误：%v", rec))
		}
	}()
	route := stripPrefix(r.URL.Path)
	switch {
	case route == "/api/me":
		uid, _ := currentUID(r)
		writeJSON(w, http.StatusOK, map[string]any{"uid": uid, "username": r.Header.Get("X-Trim-Username"), "isadmin": r.Header.Get("X-Trim-Isadmin") == "1"})
	case route == "/api/settings" && r.Method == http.MethodGet:
		s.apiSettingsGet(w, r)
	case route == "/api/settings/organize" && r.Method == http.MethodPut:
		s.apiOrganizeSettingsPut(w, r)
	case route == "/api/fs/list" && r.Method == http.MethodGet:
		s.apiFSList(w, r)
	case route == "/api/rename/files" && r.Method == http.MethodGet:
		s.apiRenameFiles(w, r)
	case route == "/api/rename/history" && r.Method == http.MethodGet:
		limit := 20
		if _, err := fmt.Sscanf(r.URL.Query().Get("limit"), "%d", &limit); err != nil || limit <= 0 {
			limit = 20
		}
		h := loadHistory()
		if len(h) > limit {
			h = h[:limit]
		}
		writeJSON(w, http.StatusOK, map[string]any{"history": h})
	case route == "/api/rename/preview" && r.Method == http.MethodPost:
		s.apiRenamePreview(w, r)
	case route == "/api/rename/execute" && r.Method == http.MethodPost:
		s.apiRenameExecute(w, r)
	case strings.HasPrefix(route, "/api/rename/undo/") && r.Method == http.MethodPost:
		s.apiRenameUndo(w, r, strings.TrimPrefix(route, "/api/rename/undo/"))
	case route == "/api/dedup/scan" && r.Method == http.MethodPost:
		s.apiDedupScan(w, r)
	case route == "/api/emptydirs/scan" && r.Method == http.MethodPost:
		s.apiEmptyDirsScan(w, r)
	case route == "/api/largefiles/scan" && r.Method == http.MethodPost:
		s.apiLargeFilesScan(w, r)
	case route == "/api/organize/preview" && r.Method == http.MethodPost:
		s.apiOrganizePreview(w, r)
	case route == "/api/organize/execute" && r.Method == http.MethodPost:
		s.apiOrganizeExecute(w, r)
	case route == "/api/organize/status" && r.Method == http.MethodGet:
		s.apiOrganizeStatus(w, r)
	case route == "/api/organize/cancel" && r.Method == http.MethodPost:
		s.apiOrganizeCancel(w, r)
	case route == "/api/organize/batches" && r.Method == http.MethodGet:
		s.apiOrganizeBatches(w, r)
	case strings.HasPrefix(route, "/api/organize/batches/") && r.Method == http.MethodDelete:
		s.apiOrganizeBatchDelete(w, r, strings.TrimPrefix(route, "/api/organize/batches/"))
	case strings.HasPrefix(route, "/api/organize/undo/") && r.Method == http.MethodPost:
		s.apiOrganizeUndo(w, r, strings.TrimPrefix(route, "/api/organize/undo/"))
	default:
		s.serveStatic(w, r, route)
	}
}

// serveStatic 提供 www/ 静态文件（含目录穿越与软链逃逸防护）。
func (s *server) serveStatic(w http.ResponseWriter, r *http.Request, route string) {
	rel := strings.TrimPrefix(route, "/")
	if rel == "" || rel == "rename" || rel == "rename.html" {
		rel = "index.html"
	}
	target := filepath.Join(wwwDir, filepath.FromSlash(rel))
	absWww, _ := filepath.Abs(wwwDir)
	absTarget, _ := filepath.Abs(target)
	if absTarget != absWww && !strings.HasPrefix(absTarget, absWww+string(os.PathSeparator)) {
		writeError(w, http.StatusBadRequest, "Bad Request")
		return
	}
	st, err := os.Stat(target)
	if err != nil || st.IsDir() {
		writeError(w, http.StatusNotFound, "Not Found")
		return
	}
	realTarget, _ := filepath.EvalSymlinks(target)
	realWww, _ := filepath.EvalSymlinks(wwwDir)
	if realWww != "" && !strings.HasPrefix(realTarget, realWww+string(os.PathSeparator)) {
		writeError(w, http.StatusBadRequest, "Bad Request")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, target)
}

type dirEntryInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// volRootPattern 匹配存储卷根路径（/vol1、/vol2/ 等）。
var volRootPattern = regexp.MustCompile(`^/vol\d+/?$`)

// homeViewPath 目录选择器「我的文件」聚合视图的虚拟路径（聚合各卷 /volX/<uid> 下的一级子目录，与 fnOS 网页「我的文件」一致）。
const homeViewPath = "/home"

// userRootPattern 匹配用户空间根路径（/vol1/1000 等，1000 为 uid）。
var userRootPattern = regexp.MustCompile(`^/vol\d+/\d+/?$`)

// volTeamRootPattern 匹配团队空间容器路径（/vol1/@team 等）：该层不做整体校验，仅列出用户有权限的团队目录。
var volTeamRootPattern = regexp.MustCompile(`^/vol\d+/@team/?$`)

// apiFSListHome 列出「我的文件」聚合视图：扫描所有卷的 /volX/<uid>，汇总其下一级子目录（逐个校验权限）。
func (s *server) apiFSListHome(w http.ResponseWriter, r *http.Request) {
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	vols, err := os.ReadDir("/")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取卷列表失败："+err.Error())
		return
	}
	var dirs []dirEntryInfo
	seen := make(map[string]bool)
	for _, vol := range vols {
		if !vol.IsDir() || !strings.HasPrefix(vol.Name(), "vol") {
			continue
		}
		// 个人空间：/volX/<uid> 下的一级子目录
		userRoot := "/" + vol.Name() + "/" + strconv.Itoa(uid)
		entries, err := os.ReadDir(userRoot)
		if err == nil {
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".") || strings.HasPrefix(e.Name(), "@") || !e.IsDir() {
					continue
				}
				child := userRoot + "/" + e.Name()
				if aclRequire(r, child, "readable") != nil {
					continue
				}
				name := e.Name()
				if seen[name] {
					name += "（" + vol.Name() + "）" // 跨卷重名子目录加卷标注区分
				}
				seen[name] = true
				dirs = append(dirs, dirEntryInfo{Name: name, Path: child})
			}
		}
		// 团队目录：/volX/@team/<团队名>（用户被授权的才显示，ACL 校验过滤；应用需在应用中心配置该路径的访问权限）
		teamRoot := "/" + vol.Name() + "/@team"
		teamEntries, err := os.ReadDir(teamRoot)
		if err == nil {
			for _, e := range teamEntries {
				if strings.HasPrefix(e.Name(), ".") || !e.IsDir() {
					continue
				}
				child := teamRoot + "/" + e.Name()
				if aclRequire(r, child, "readable") != nil {
					continue
				}
				name := e.Name() + "（团队）"
				if seen[name] {
					name += "（" + vol.Name() + "）"
				}
				seen[name] = true
				dirs = append(dirs, dirEntryInfo{Name: name, Path: child})
			}
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return naturalLess(dirs[i].Name, dirs[j].Name) })
	writeJSON(w, http.StatusOK, map[string]any{"current": homeViewPath, "parent": "/", "dirs": dirs})
}
// 卷根（/vol1 等）本身通常没有面向用户的 ACL 授权（权限边界在其下的用户目录），整体校验失败时
// 降级为对每个一级子目录单独校验，仅返回当前用户可读的子目录——与 fnOS 网页「只显示有权目录」的行为一致。
func (s *server) apiFSList(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if strings.TrimRight(path, "/") == strings.TrimRight(homeViewPath, "/") {
		s.apiFSListHome(w, r)
		return
	}
	st, err := os.Stat(path)
	if err != nil || !st.IsDir() {
		if msg := accessDeniedText(err); msg != "" {
			writeError(w, http.StatusForbidden, msg)
			return
		}
		writeError(w, http.StatusNotFound, "目录不存在")
		return
	}
	allowed := aclRequire(r, path, "readable") == nil
	if !allowed && !volRootPattern.MatchString(path) && !volTeamRootPattern.MatchString(path) {
		logf("fs/list denied path=%s", path)
		writeError(w, http.StatusForbidden, "当前用户对 "+path+" 无读取权限")
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取目录失败："+err.Error())
		return
	}
	var dirs []dirEntryInfo
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || !e.IsDir() {
			continue
		}
		child := filepath.Join(path, e.Name())
		if !allowed {
			// 卷根降级模式：逐个子目录校验（含属主兜底），无权限的不返回
			if aclRequire(r, child, "readable") != nil {
				continue
			}
		}
		dirs = append(dirs, dirEntryInfo{Name: e.Name(), Path: child})
	}
	sort.Slice(dirs, func(i, j int) bool { return naturalLess(dirs[i].Name, dirs[j].Name) })
	parent := filepath.Dir(strings.TrimRight(path, "/"))
	if parent == "" || !filepath.IsAbs(parent) {
		parent = "/"
	}
	// 用户空间根（/volX/<uid>）的内容与「我的文件」聚合视图重复，其上级（卷根）或其本身作为上级时都直接进入「我的文件」；
	// 团队目录（/volX/@team/<名>）的上级（@team 容器层）同理，避免停留在无权限的中间层
	if userRootPattern.MatchString(parent) || volRootPattern.MatchString(parent) || volTeamRootPattern.MatchString(parent) {
		parent = homeViewPath
	}
	writeJSON(w, http.StatusOK, map[string]any{"current": path, "parent": parent, "dirs": dirs})
}

type fileEntryInfo struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"` // 修改时间（Unix 秒），供前端按时间排序决定编号顺序
}

// apiRenameFiles 列目录下待重命名文件（自然排序），extensions 为逗号分隔过滤（空=全部）。
func (s *server) apiRenameFiles(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	st, err := os.Stat(path)
	if err != nil || !st.IsDir() {
		if msg := accessDeniedText(err); msg != "" {
			writeError(w, http.StatusForbidden, msg)
			return
		}
		writeError(w, http.StatusNotFound, "目录不存在")
		return
	}
	if err := aclRequire(r, path, "readable"); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	extParam := strings.ToLower(r.URL.Query().Get("extensions"))
	var extFilter map[string]bool
	if extParam != "" {
		extFilter = make(map[string]bool)
		for _, e := range strings.Split(extParam, ",") {
			if e = strings.TrimSpace(e); e != "" {
				extFilter[e] = true
			}
		}
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取目录失败："+err.Error())
		return
	}
	var files []fileEntryInfo
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || e.IsDir() {
			continue
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(e.Name())), ".")
		if extFilter != nil && !extFilter[ext] {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileEntryInfo{Name: e.Name(), Path: filepath.Join(path, e.Name()), Size: info.Size(), Mtime: info.ModTime().Unix()})
	}
	sort.Slice(files, func(i, j int) bool { return naturalLess(files[i].Name, files[j].Name) })
	writeJSON(w, http.StatusOK, map[string]any{"files": files, "current": path})
}

// renameOne 单个改名：路径合法 → ACL(writable) → os.Rename。
func renameOne(r *http.Request, src, newName string) error {
	newName = strings.TrimSpace(newName)
	if newName == "" || newName == "." || newName == ".." || illegalNameRe.MatchString(newName) {
		return errors.New("文件名非法")
	}
	st, err := os.Lstat(src)
	if err != nil || st.IsDir() {
		if msg := accessDeniedText(err); msg != "" {
			return errors.New(msg)
		}
		return errors.New("原文件不存在")
	}
	dst := filepath.Join(filepath.Dir(src), newName)
	if absSrc, _ := filepath.Abs(src); absSrc == dst || filepath.Clean(dst) == filepath.Clean(src) {
		return errors.New("名称未变化")
	}
	if _, err := os.Lstat(dst); err == nil {
		return errors.New("目标名称已存在")
	}
	if err := aclRequire(r, src, "writable"); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return fmt.Errorf("改名失败：%w", err)
	}
	logf("renamed %s -> %s", src, dst)
	return nil
}

func (s *server) apiRenamePreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Files    []string       `json:"files"`
		Template renameTemplate `json:"template"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.Files) == 0 {
		writeError(w, http.StatusBadRequest, "请选择要重命名的文件")
		return
	}
	for _, fp := range body.Files {
		if _, err := os.Lstat(fp); err != nil {
			writeError(w, http.StatusBadRequest, "文件列表包含不存在的路径")
			return
		}
	}
	if body.Template.Mode == "series" && strings.TrimSpace(body.Template.SeriesName) == "" {
		writeError(w, http.StatusBadRequest, "请填写名称")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"preview": buildPreview(body.Files, body.Template)})
}

func decodeBody(r *http.Request, v any) error {
	defer func() { _ = r.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodySize))
	if err != nil {
		return errors.New("读取请求体失败")
	}
	if len(raw) == 0 {
		return errors.New("请求体为空")
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return errors.New("请求体 JSON 解析失败")
	}
	return nil
}

type renameResult struct {
	OriginalPath string `json:"original_path"`
	NewName      string `json:"new_name"`
	OK           bool   `json:"ok"`
	Message      string `json:"message"`
}

func (s *server) apiRenameExecute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RenameList []struct {
			OriginalPath string `json:"original_path"`
			NewName      string `json:"new_name"`
		} `json:"rename_list"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.RenameList) == 0 {
		writeError(w, http.StatusBadRequest, "请提供重命名列表")
		return
	}
	var results []renameResult
	var done []historyPair
	for _, item := range body.RenameList {
		if item.OriginalPath == "" || item.NewName == "" {
			continue
		}
		if err := renameOne(r, item.OriginalPath, item.NewName); err != nil {
			results = append(results, renameResult{OriginalPath: item.OriginalPath, NewName: item.NewName, OK: false, Message: err.Error()})
			continue
		}
		results = append(results, renameResult{OriginalPath: item.OriginalPath, NewName: item.NewName, OK: true})
		done = append(done, historyPair{OriginalPath: item.OriginalPath, NewPath: filepath.Join(filepath.Dir(item.OriginalPath), item.NewName)})
	}
	if len(done) > 0 {
		uid, _ := currentUID(r)
		h := loadHistory()
		h = append([]historyEntry{{
			OperationID: fmt.Sprintf("%d%d", time.Now().UnixNano()%1e12, uid),
			RenamedAt:   time.Now().Format("2006-01-02 15:04:05"),
			UID:         uid,
			Username:    r.Header.Get("X-Trim-Username"),
			FileCount:   len(done),
			Files:       done,
		}}, h...)
		saveHistory(h)
	}
	writeJSON(w, http.StatusOK, map[string]any{"success_count": len(done), "fail_count": len(body.RenameList) - len(done), "results": results})
}

func (s *server) apiRenameUndo(w http.ResponseWriter, r *http.Request, operationID string) {
	if operationID == "" {
		writeError(w, http.StatusBadRequest, "缺少操作 ID")
		return
	}
	h := loadHistory()
	idx := -1
	for i, e := range h {
		if e.OperationID == operationID {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeError(w, http.StatusNotFound, "操作记录不存在")
		return
	}
	entry := h[idx]
	undone := 0
	var failed []map[string]string
	for _, pair := range entry.Files {
		if _, err := os.Lstat(pair.NewPath); err != nil {
			failed = append(failed, map[string]string{"path": pair.NewPath, "message": "文件不存在"})
			continue
		}
		if err := renameOne(r, pair.NewPath, filepath.Base(pair.OriginalPath)); err != nil {
			failed = append(failed, map[string]string{"path": pair.NewPath, "message": err.Error()})
			continue
		}
		undone++
	}
	h = append(h[:idx], h[idx+1:]...)
	saveHistory(h)
	writeJSON(w, http.StatusOK, map[string]any{"success": len(failed) == 0, "success_count": undone, "fail_count": len(failed), "failed": failed})
}

// ---------- 启动 ----------

func main() {
	_ = os.MkdirAll(pkgVar, 0o755)
	if err := os.Remove(sockPath); err != nil && !os.IsNotExist(err) {
		logf("remove stale socket error=%s", err)
	}
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		logf("listen unix socket failed path=%s error=%s", sockPath, err)
		os.Exit(1)
	}
	if err := os.Chmod(sockPath, 0o666); err != nil {
		logf("chmod socket error=%s", err)
	}
	logf("fn-file-toolkit listening on unix socket %s (www=%s, acl_token=%s)", sockPath, wwwDir, map[bool]string{true: "yes", false: "no"}[apiToken != ""])
	srv := &http.Server{Handler: newServer().mux}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		<-sig
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logf("serve error=%s", err)
		os.Exit(1)
	}
	_ = os.Remove(sockPath)
}
