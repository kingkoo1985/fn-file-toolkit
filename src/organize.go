// 文件归档（按拍摄时间整理）计划阶段：组合 EXIF/视频元数据/文件名/目录名/mtime 信号链产出移动计划，
// 只做计划不做移动（零删除）；执行阶段与 HTTP 端点由后续模块提供。
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// organizeSignals 归档日期信号链开关，决定 decideDate 尝试哪些信号源。
type organizeSignals struct {
	Exif     bool `json:"exif"`
	Video    bool `json:"video"`
	Filename bool `json:"filename"`
	Dirname  bool `json:"dirname"`
	Mtime    bool `json:"mtime"`
}

// organizeOptions 一次归档计划的参数。
type organizeOptions struct {
	Root           string          `json:"root"`
	Prefix         string          `json:"prefix"`
	Template       string          `json:"template"` // month | day | year
	Recursive      bool            `json:"recursive"`
	Signals        organizeSignals `json:"signals"`
	CleanEmptyDirs bool            `json:"clean_empty_dirs"` // 归档后清理被搬空的源目录（含其变空的父级链，只删空目录）
	MergeSmallDirs bool            `json:"merge_small_dirs"` // 归档后把文件数不足 SmallDirMin 的产物小目录顺延并入其后第一个达标目录
	SmallDirMin    int             `json:"small_dir_min"`    // 并小目录阈值（<=0 按 10 处理）
}

// organizeItem 单个文件的移动计划项。
type organizeItem struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Source string `json:"source"`         // exif|video|filename|dirname|mtime|pending
	Meta   string `json:"meta,omitempty"` // 预览抽样备注「机型 HH:MM」（仅 exif 信号项、每目录≤5 条抽样填充）：相机时钟漂移无法自动判定，摆给用户人工核对；批次文件与执行路径不使用
}

// organizeCounts 计划统计：三项互斥——Planned 为按日期归档的项数，Pending 为落入待归类的项数，
// Duplicates 为目标已存在同内容同名而无需移动的项数（不进 items）；
// HashFailures 为冲突预判时 quickHash 读失败的次数（有意安全降级、照常进 items 的计数，执行期 uniqueDest 兜底）。
type organizeCounts struct {
	Planned      int `json:"planned"`
	Duplicates   int `json:"duplicates"`
	Pending      int `json:"pending"`
	HashFailures int `json:"hash_failures"`
	Archived     int `json:"archived"` // root 一级日期命名的已有目录（视为已归档区）整棵跳过的数量
	Prefixed     int `json:"prefixed"` // root 一级以当前前缀开头的已有目录数量（上次整理未还原，execute 将拒绝）
}

// organizeStableWindow 文件写入稳定期：mtime 距 now 不足该窗口（含时钟偏差导致的未来时间）视为
// 仍在写入，本轮完全跳过（不计入任何统计），下轮再收。
const organizeStableWindow = 60 * time.Second

// organizeHashChunk 归档流程内部判重（冲突预判/同内容判定/残局闭环）使用的 quickHash 采样段大小，固定 64KB，与去重扫描的可配置档位无关。
const organizeHashChunk = 64 << 10

// exifDateExts / videoDateExts 触发对应元数据解析的扩展名（小写、带点）：
// 非媒体扩展名跳过 EXIF/视频两级，省无谓 IO。
var (
	exifDateExts  = map[string]bool{".jpg": true, ".jpeg": true, ".heic": true, ".heif": true, ".tif": true, ".tiff": true}
	videoDateExts = map[string]bool{".mp4": true, ".mov": true, ".m4v": true}
)

// saneDate 统一年份护栏：早于 1980 或晚于 now+1 天的日期判垃圾（各信号源的 epoch 误差、设备时钟错乱、
// 白名单边缘脏值），由 decideDate 沿链降级到下一信号源兜底。
func saneDate(t time.Time, now time.Time) bool {
	return t.Year() >= 1980 && !t.After(now.Add(24*time.Hour))
}

// destSegment 由归档日期按模板拼目录段：month=YYYYMM、day=YYYYMMDD、year=YYYY（未知模板按 month）。
// 直接用年月日数字拼接、不做时区相关格式化，字面解析的时间也最稳。
func destSegment(t time.Time, template string) string {
	switch template {
	case "day":
		return fmt.Sprintf("%04d%02d%02d", t.Year(), int(t.Month()), t.Day())
	case "year":
		return fmt.Sprintf("%04d", t.Year())
	default:
		return fmt.Sprintf("%04d%02d", t.Year(), int(t.Month()))
	}
}

// decideDate 按勾选信号链 exif→video→filename→dirname→mtime 为单个文件取归档日期：
// EXIF/视频按扩展名触发；每个候选日期过 saneDate 护栏，垃圾值沿链降级；全链落空返回 ok=false（由调用方兜 pending）。
func decideDate(path string, name string, info fs.FileInfo, dirDate time.Time, hasDirDate bool, sigs organizeSignals, now time.Time) (t time.Time, source string, ok bool) {
	ext := strings.ToLower(filepath.Ext(name))
	if sigs.Exif && exifDateExts[ext] {
		if t, ok := readEXIFDate(path); ok && saneDate(t, now) {
			return t, "exif", true
		}
	}
	if sigs.Video && videoDateExts[ext] {
		if t, ok := readVideoDate(path); ok && saneDate(t, now) {
			return t, "video", true
		}
	}
	if sigs.Filename {
		if t, ok := parseFilenameDate(name); ok && saneDate(t, now) {
			return t, "filename", true
		}
	}
	if sigs.Dirname && hasDirDate && saneDate(dirDate, now) {
		return dirDate, "dirname", true
	}
	if sigs.Mtime {
		if t := info.ModTime(); saneDate(t, now) {
			return t, "mtime", true
		}
	}
	return time.Time{}, "", false
}

// organizePlan 一次归档计划的完整产出：Items 为全部待移动项（含待归类项，From→To），
// Pending/Duplicates 为异常明细（Pending 行 To 留空；Duplicates 行 From=第二份路径、To=已存在那份路径）。
type organizePlan struct {
	Items      []organizeItem
	Pending    []organizeItem
	Duplicates []organizeItem
	Counts     organizeCounts
	SyncHint   bool
}

// organizeScanWorkers 预览/执行计划期的并发分析线程数：单文件分析（读头窗解析 EXIF/视频元数据、
// 冲突预判 quickHash）以磁盘 IO 为主，串行时排队延迟叠加解析开销，千张照片要分钟级；8 并发在
// HDD 排队读与 CPU 解析间重叠，实测数量级提速，且都是只读操作、结果按收集顺序回填，无竞态。
const organizeScanWorkers = 8

// planOrganize 扫描 Root 产出归档移动计划（不移动任何文件）。
// 两遍遍历：先 WalkDir 收集各层目录的 parseDirDate 继承日期并标记前缀排除目录，
// 再 walkFiles 快速收集文件清单（拿到总数做进度），并发逐个 decideDate + 冲突预判
//（目标已存在同名时按 size+quickHash 判重：全同计入 Duplicates 不进 items，不同则照常进 items，
// 序号留执行期 uniqueDest 处理）；progress 每完成一个文件回调（done, total），可为 nil。
// syncHint 为 root 一级存在 .syncthing 或 .sync 开头隐藏目录（walkFiles 会挡隐藏条目，需单独查一层）。
func planOrganize(opts organizeOptions, now time.Time, progress func(done, total int)) (organizePlan, error) {
	root := filepath.Clean(opts.Root)
	sep := string(os.PathSeparator)
	var plan organizePlan
	counts := &plan.Counts

	// 同步软件检测：只看 root 一级条目
	if entries, rerr := os.ReadDir(root); rerr == nil {
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), ".sync") { // .syncthing 亦以 .sync 开头
				plan.SyncHint = true
				break
			}
		}
	}

	// 第一遍：目录日期继承表（目录路径 → 最近一层命中 parseDirDate 的日期，含 root 名字）与前缀排除目录
	dirDates := make(map[string]time.Time)
	var excludedDirs []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if path != root {
			name := d.Name()
			if skipScanEntry(name) || (opts.Prefix != "" && strings.HasPrefix(name, opts.Prefix)) {
				if filepath.Dir(path) == root && opts.Prefix != "" && strings.HasPrefix(name, opts.Prefix) {
					counts.Prefixed++ // root 一级前缀目录计数：预览时提示「已有该前缀归档，执行前需还原或换前缀」
				}
				excludedDirs = append(excludedDirs, path)
				return fs.SkipDir
			}
			// root 一级日期命名的目录（如手动去前缀后的 202605、2026-05-12 出游）视为已归档区：
			// 整棵跳过、不再纳入计划，避免换/去前缀后把已归档文件重新移动一遍；深层日期目录不排
			//（dirname 信号与相册导出目录归档场景依赖它们）。
			if filepath.Dir(path) == root {
				if _, ok := parseDirDate(name); ok {
					excludedDirs = append(excludedDirs, path)
					counts.Archived++
					return fs.SkipDir
				}
			}
		}
		if t, ok := parseDirDate(d.Name()); ok {
			dirDates[path] = t
		} else if pt, ok := dirDates[filepath.Dir(path)]; ok {
			dirDates[path] = pt // 自身不命中则沿用最近命中的祖先
		}
		return nil
	})
	if err != nil {
		return plan, fmt.Errorf("收集目录日期中断: %w", err)
	}

	// 第二遍 A：快速收集文件清单（只 stat 过滤，不做解析）——先拿到总数，进度才有分母
	type planScanFile struct {
		path       string
		name       string
		info       fs.FileInfo
		dirDate    time.Time
		hasDirDate bool
	}
	var files []planScanFile
	_, err = walkFiles(root, func(path string, info fs.FileInfo) error {
		name := filepath.Base(path)
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".tmp") || strings.HasSuffix(lower, ".kkpart") {
			return nil
		}
		if !opts.Recursive && filepath.Dir(path) != root {
			return nil
		}
		for _, ex := range excludedDirs {
			if strings.HasPrefix(path, ex+sep) {
				return nil
			}
		}
		if info.Size() == 0 || now.Sub(info.ModTime()) < organizeStableWindow {
			return nil
		}
		dirDate, hasDirDate := dirDates[filepath.Dir(path)]
		files = append(files, planScanFile{path: path, name: name, info: info, dirDate: dirDate, hasDirDate: hasDirDate})
		return nil
	})
	if err != nil {
		return plan, fmt.Errorf("扫描文件中断: %w", err)
	}

	// 第二遍 B：并发分析（decideDate 读头窗解析 + 冲突预判 quickHash，纯只读），结果按收集顺序回填保证输出稳定
	type planFileResult struct {
		to       string // 目标完整路径
		source   string
		dated    bool
		dupSelf  bool // 判定为重复：计 Duplicates 不进 Items
		hashFail bool // 判重哈希读失败（安全降级，照常进 Items）
	}
	results := make([]planFileResult, len(files))
	var doneCount int64
	idxCh := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < organizeScanWorkers && w < len(files); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idxCh {
				f := files[i]
				t, source, dated := decideDate(f.path, f.name, f.info, f.dirDate, f.hasDirDate, opts.Signals, now)
				if !dated {
					source = "pending"
				}
				destDir := filepath.Join(root, opts.Prefix+"待归类")
				if dated {
					destDir = filepath.Join(root, opts.Prefix+destSegment(t, opts.Template))
				}
				var res planFileResult
				res.to = filepath.Join(destDir, f.name)
				res.source = source
				res.dated = dated
				// 冲突预判：目标已存在同名，size+quickHash 全同 → 计 Duplicates 不产生移动项；不同 → 照常进 items。
				// 有意的安全降级：任一侧 quickHash 读失败（文件被占用、权限等）不判重、照常进 items，由执行期 uniqueDest 兜底，
				// 并计入 HashFailures 让用户可感知；宁可多留一步重命名也不在不确定时丢弃移动项。
				if st, serr := os.Stat(res.to); serr == nil && st.Size() == f.info.Size() {
					srcFP, e1 := quickHash(f.path, f.info.Size(), "md5", organizeHashChunk)
					dstFP, e2 := quickHash(res.to, st.Size(), "md5", organizeHashChunk)
					if e1 != nil || e2 != nil {
						res.hashFail = true
					} else if srcFP == dstFP {
						res.dupSelf = true
					}
				}
				results[i] = res
				if progress != nil {
					progress(int(atomic.AddInt64(&doneCount, 1)), len(files))
				}
			}
		}()
	}
	for i := range files {
		idxCh <- i
	}
	close(idxCh)
	wg.Wait()

	// 第二遍 C：按收集顺序串行汇总（计数与明细顺序与串行版完全一致）
	for i, res := range results {
		f := files[i]
		if res.hashFail {
			counts.HashFailures++
		}
		if res.dupSelf {
			counts.Duplicates++
			plan.Duplicates = append(plan.Duplicates, organizeItem{From: f.path, To: res.to, Source: "duplicate"})
			continue
		}
		plan.Items = append(plan.Items, organizeItem{From: f.path, To: res.to, Source: res.source})
		if res.dated {
			counts.Planned++
		} else {
			counts.Pending++
			plan.Pending = append(plan.Pending, organizeItem{From: f.path, Source: res.source}) // 明细行 To 留空
		}
	}
	return plan, nil
}

// moveFileSafe 移动文件（默认路径）：优先同卷 renameNoReplace（单二进制 Linux 部署为单根文件系统语义，
// rename 失败如跨卷 EXDEV 时由 moveFileSafeEx 内部降级走跨卷 copy）。
func moveFileSafe(src, dst string) error {
	return moveFileSafeEx(src, dst, false)
}

// renameNoReplace 移动/重命名的不覆盖原语（包级 var 便于测试注入 stub 模拟「目标被外部抢占」竞态）：
// 目标已存在时返回 fs.ErrExist 而绝不替换其内容。Linux 生产路径为内核级原子语义 renameat2(RENAME_NOREPLACE)，
// 消灭「先 Lstat 探测空闲、后 rename 原子替换」两步之间外部进程抢占目标名导致的覆盖（Critical 审查）。
var renameNoReplace = renameNoReplaceSyscall

// renameFallback 无 renameat2 可用时的降级实现：Lstat 探测目标空闲后 os.Rename。
// 探测与移动之间存在无法消除的微小窗口（仅老内核/Windows 开发态走到这里）；探测到非「不存在」的
// 其他错误（权限等）原样返回，由调用方按普通失败处理——不确定时不动文件。
func renameFallback(src, dst string) error {
	if _, err := os.Lstat(dst); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else {
		return fs.ErrExist // 目标已存在：不覆盖
	}
	return os.Rename(src, dst)
}

// moveFileSafeEx 移动执行器：forceCopy=false 先试 renameNoReplace（同卷原子移动），失败降级走 copy；
// forceCopy=true 跳过 rename 直接 copy（测试模拟跨卷与未来显式跨卷场景的注入点）。
// 覆盖前提：调用方须先对 dst 做过 uniqueDest 空闲探测，且在单 goroutine 的运行互斥锁内执行；
// 即使如此，探测后、移动前目标名仍可能被外部进程（SMB/文件管理器/同步软件）抢占——因此实际移动
// 一律走 renameNoReplace：目标已存在（EEXIST）即整项计失败不覆盖，用户重跑时经判重或序号幂等恢复。
// copy 路径：io.Copy 写入 dst 同目录临时名 dst+".kkpart" → 写完 chmod 保源权限 → renameNoReplace 临时名到 dst
// （对上一次中断残留的同名 .kkpart 由 O_TRUNC 直接截断覆盖）→ 最后删源完成移动。
func moveFileSafeEx(src, dst string, forceCopy bool) error {
	if !forceCopy {
		if err := renameNoReplace(src, dst); err == nil {
			return nil
		} else if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("目标 %s 已被外部占用，为避免覆盖已跳过（重跑将自动判重或加序号）", dst)
		} // rename 失败（如跨卷 EXDEV、目标目录另置）降级走 copy 路径
	}
	st, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("读取源文件信息失败 %s: %w", src, err)
	}
	sf, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("打开源文件失败 %s: %w", src, err)
	}
	defer func() { _ = sf.Close() }()
	tmp := dst + ".kkpart"
	df, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return fmt.Errorf("创建临时文件失败 %s: %w", tmp, err)
	}
	if _, err = io.Copy(df, sf); err != nil {
		_ = df.Close()
		_ = os.Remove(tmp) // 半成品 .kkpart 残件非用户文件，尽力清理避免占盘
		return fmt.Errorf("复制内容中断 %s -> %s: %w", src, tmp, err)
	}
	if err = df.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("关闭临时文件失败 %s: %w", tmp, err)
	}
	if err = os.Chmod(tmp, st.Mode().Perm()); err != nil { // Windows 上为空操作
		_ = os.Remove(tmp)
		return fmt.Errorf("保留源权限失败 %s: %w", tmp, err)
	}
	if err = renameNoReplace(tmp, dst); err != nil { // 目标目录内原子改名且绝不覆盖：目标被外部抢占（EEXIST）时丢弃临时件、源完好
		_ = os.Remove(tmp)
		return fmt.Errorf("临时文件转正失败 %s -> %s: %w", tmp, dst, err)
	}
	_ = sf.Close()                        // 删源前先关句柄：Windows 打开中的文件不可删除（defer 里再关一次无害）
	if err = os.Remove(src); err != nil { // 转正成功后删源；此处失败构成残局（预检后的漏网：探测通过后文件才被锁），不做自动闭环
		return fmt.Errorf("已复制到 %s 但删除源失败 %s: %w（源可能被占用；残留副本可稍后在重复清单中勾选移入回收站清理）", dst, src, err)
	}
	return nil
}

// uniqueDest 目标路径已占用时生成 "stem (N).ext" 序号名：N 从 2 起递增探测到第一个空位
// （连环占用依次取 (3)、(4)…）。探测用 os.Lstat，符号链接本身也算占用；仅 ErrNotExist 视为空闲，
// 其他探测错误（权限等）保守视为占用继续换下一个序号，避免在不确定时覆写已有文件；探测上限兜底防死循环。
func uniqueDest(dst string) string {
	if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
		return dst // dst 空闲，原样返回
	}
	ext := filepath.Ext(dst)
	stem := strings.TrimSuffix(dst, ext)
	for n := 2; n < 2+10000; n++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		if _, err := os.Lstat(cand); errors.Is(err, fs.ErrNotExist) {
			return cand
		}
	}
	return fmt.Sprintf("%s (%d)%s", stem, 2+10000, ext) // 探测上限兜底（正常不可能达到）
}

// sameFileContent 保守判断两路径内容是否全同：size 不同或任一侧 stat/quickHash 读失败 → 一律 false
// （不确定即不判同）；size+quickHash 全同才 true。判据与 resolveStaleCopy 一致但语义不同：
// 本函数只比较不删源，供执行期「目标名被占用时是否判重」使用（F1 第二份留原地），勿与残局闭环的删源混用。
func sameFileContent(a, b string) bool {
	as, err := os.Lstat(a)
	if err != nil {
		return false
	}
	bs, err := os.Lstat(b)
	if err != nil {
		return false
	}
	if as.Size() != bs.Size() {
		return false
	}
	afp, e1 := quickHash(a, as.Size(), "md5", organizeHashChunk)
	bfp, e2 := quickHash(b, bs.Size(), "md5", organizeHashChunk)
	return e1 == nil && e2 == nil && afp == bfp
}

// resolveStaleCopy 跨卷中断闭环：moveFileSafeEx 在「dst 已转正、删源前失败」的残局中 src 与 dst 同时存在，
// 比较 size+quickHash 全同则删源返回 true——这是本计划唯一合法 os.Remove 删除用户文件的场景。
// 调用方 organizeMoveOne 已先做同内容判重（F1），本闭环实际只覆盖 plan 期哈希瞬时失败降级等残窗场景。
// 任一侧不存在（残局已消或尚未发生）返回 (false, nil)；size 不同或哈希失败 → 内容不确定，保守不删返回 (false, nil)；
// stat 层面读不了才返回错误。删源失败也返回错误（此时 dst 完好，需用户介入）。
func resolveStaleCopy(src, dst string) (bool, error) {
	ss, err := os.Lstat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("读取源文件信息失败 %s: %w", src, err)
	}
	ds, err := os.Lstat(dst)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("读取目标文件信息失败 %s: %w", dst, err)
	}
	if ss.Size() != ds.Size() {
		return false, nil
	}
	srcFP, e1 := quickHash(src, ss.Size(), "md5", organizeHashChunk)
	dstFP, e2 := quickHash(dst, ds.Size(), "md5", organizeHashChunk)
	if e1 != nil || e2 != nil || srcFP != dstFP {
		return false, nil // 内容不同或哈希读不了：不确定即不动源文件，交执行期照常 move+uniqueDest
	}
	if err := os.Remove(src); err != nil {
		return false, fmt.Errorf("删除已完成副本的源文件失败 %s（目标 %s 完好）: %w", src, dst, err)
	}
	return true, nil
}

// ---------- 归档预览/执行 HTTP 端点（后台任务 + status 轮询） ----------

// organizeSep 批次文件字段分隔符（ASCII 单元分隔符 \x1f）：写入前校验两侧路径均不含它，保证逐行可逆解析。
const organizeSep = "\x1f"

// organizeBatchRetention 历史批次保留期：mtime 超过该时长的批次与报告在列批次时自动清理（过期即放弃还原线索）。
const organizeBatchRetention = 30 * 24 * time.Hour

// setOrganizePhase 互斥锁内置进度 phase（各后台任务的公共小工具）。
func (s *server) setOrganizePhase(phase string) {
	s.organizeMu.Lock()
	s.organizeProg.Phase = phase
	s.organizeMu.Unlock()
}

// organizeProgress 归档后台任务进度（preview/execute/undo 共用一份，status 端点轮询返回）。
type organizeProgress struct {
	Running bool                   `json:"running"`
	Phase   string                 `json:"phase"` // previewing|preview_done|scanning|moving|undoing|done|error
	Done    int                    `json:"done"`
	Total   int                    `json:"total"`
	UID     int                    `json:"uid"` // 发起用户 uid（归属隔离：status/cancel 按它判定非本人时遮蔽详情/拒绝取消）
	Report  *organizeReport        `json:"report"`
	Preview *organizePreviewResult `json:"preview"`
	Undo    *organizeUndoResult    `json:"undo"` // 最近一次 undo 的结果计数与明细（phase=done 时有效）
}

// organizeReport 一次执行的完整结果（落盘到 reports/<operationID>.json，强退重进可查）。
type organizeReport struct {
	UID        int      `json:"uid"`       // 发起用户 uid：落盘报告持久化归属，batches 列表与 undo 还原均按它隔离（Critical [95]）
	Cancelled  bool     `json:"cancelled"` // 执行被用户取消：剩余项未处理（不计入 Failed，前端单独提示，避免「失败 0」与明细自相矛盾）
	Moved      int      `json:"moved"`
	DupSkipped int      `json:"dup_skipped"`
	Pending    int      `json:"pending"`
	Failed     int      `json:"failed"`
	Merged     int      `json:"merged"`  // 收尾并小目录移动的文件数（旧报告无此键，前端按缺省 0 显示）
	Cleaned    int      `json:"cleaned"` // 收尾清理掉的空目录数
	FailedList []string `json:"failed_list"`
	DupList    []string `json:"dup_list"`
}

// newOrganizeReport 构造全部列表字段非 nil 的空报告：Go nil slice 序列化为 JSON null，前端对
// failed_list/dup_list 直接 .length 会 TypeError 渲染崩溃（Critical [95]，执行成功零失败
// 的主路径必现），故一切会进 JSON 的报告（execute 构造与落盘报告回放）均须保证空时输出 []。
func newOrganizeReport() organizeReport {
	return organizeReport{FailedList: []string{}, DupList: []string{}}
}

// normalizeReportLists 就地把报告的 nil 列表字段兜底为空切片：旧版落盘报告（或外部编辑）的空列表
// 可能是 JSON null（反序列化为 nil slice），任何把盘上报告回吐给前端的路径（status 回放、batches 附带报告）
// 都须先过此兜底，保证输出 [] 而非 null，前端 .length/.map 不崩（Critical [95] 同款防御）。
func normalizeReportLists(rep *organizeReport) {
	if rep.FailedList == nil {
		rep.FailedList = []string{}
	}
	if rep.DupList == nil {
		rep.DupList = []string{}
	}
}

// organizePreviewGroup 预览聚合形态的单个目标目录分组：正常项不逐行返回，按目录聚合 + 抽样防前端卡死。
type organizePreviewGroup struct {
	Dir    string         `json:"dir"`
	Count  int            `json:"count"`
	Sample []organizeItem `json:"sample"`
}

// organizePreviewResult 预览结果：分组聚合 + 待定/内容重复异常明细全列。
type organizePreviewResult struct {
	Groups     []organizePreviewGroup `json:"groups"`
	Pending    []organizeItem         `json:"pending"`
	Duplicates []organizeItem         `json:"duplicates"`
	Counts     organizeCounts         `json:"counts"`
	SyncHint   bool                   `json:"sync_hint"`
}

// newOperationID 生成可读且不撞的操作 ID：时间戳段-3 位随机段（如 20261204-153000-x7k）。
func newOperationID() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var raw [3]byte
	if _, err := rand.Read(raw[:]); err != nil {
		n := time.Now().UnixNano() // 随机源异常时用纳秒时钟兜底，保证仍有区分度
		raw[0], raw[1], raw[2] = byte(n), byte(n>>8), byte(n>>16)
	}
	seg := make([]byte, len(raw))
	for i, c := range raw {
		seg[i] = alphabet[int(c)%len(alphabet)]
	}
	return time.Now().Format("20060102-150405") + "-" + string(seg)
}

// buildPreviewResult 把计划聚合为预览结果：正常项按目标目录聚合 + 每目录抽样最多 5 条，
// 待定/内容重复异常明细全列；分组按目录名排序保证输出稳定。
// 所有切片字段保证非 nil（空目录/已归档目录二次预览时 Items/Pending/Duplicates 均为空）：
// Go nil slice 序列化为 JSON null，前端对 groups/pending/duplicates 直接 .length/.map 会 TypeError 渲染崩溃（Critical [95]）。
func buildPreviewResult(root string, plan organizePlan) organizePreviewResult {
	groupIdx := make(map[string]int)
	groups := []organizePreviewGroup{}
	for _, it := range plan.Items {
		dir := filepath.Dir(it.To)
		if rel, rerr := filepath.Rel(root, dir); rerr == nil {
			dir = rel
		}
		idx, ok := groupIdx[dir]
		if !ok {
			idx = len(groups)
			groupIdx[dir] = idx
			groups = append(groups, organizePreviewGroup{Dir: dir})
		}
		g := &groups[idx]
		g.Count++
		if len(g.Sample) < 5 {
			if it.Source == "exif" {
				it.Meta = readEXIFMetaNote(it.From) // 机型+拍摄时刻：双机时钟矛盾等异常交用户人工核对（失败为空串不展示）
			}
			g.Sample = append(g.Sample, it)
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Dir < groups[j].Dir })
	pending := plan.Pending
	if pending == nil {
		pending = []organizeItem{}
	}
	dups := plan.Duplicates
	if dups == nil {
		dups = []organizeItem{}
	}
	return organizePreviewResult{Groups: groups, Pending: pending, Duplicates: dups, Counts: plan.Counts, SyncHint: plan.SyncHint}
}

func organizeHistoryPath(opID string) string {
	return filepath.Join(pkgVar, "organize", "history", opID+".txt")
}
func organizeReportPath(opID string) string {
	return filepath.Join(pkgVar, "organize", "reports", opID+".json")
}

// appendOrganizeHistory 以 O_APPEND 逐项追加一行「原路径\x1f新路径」；调用方已保证两侧路径不含 \x1f。
func appendOrganizeHistory(path, from, to string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.WriteString(from + organizeSep + to + "\n")
	return err
}

// writeOrganizeReport 报告落盘（含重复清单，强退重进后 status 仍可回放）。
func writeOrganizeReport(opID string, rep organizeReport) error {
	if err := os.MkdirAll(filepath.Dir(organizeReportPath(opID)), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(organizeReportPath(opID), raw, 0o644)
}

// loadLastOrganizeReport 读取指定用户最近一次落盘报告（操作 ID 的时间戳前缀保证字典序即时间序），
// 从新到旧找第一个归属 uid 匹配的报告；其他用户的报告（含 uid=0 的旧版报告）一律跳过，无匹配返回 ok=false。
func loadLastOrganizeReport(uid int) (organizeReport, bool) {
	var rep organizeReport
	entries, err := os.ReadDir(filepath.Join(pkgVar, "organize", "reports"))
	if err != nil {
		return rep, false
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names))) // 字典序倒序即时间倒序
	for _, name := range names {
		raw, rerr := os.ReadFile(filepath.Join(pkgVar, "organize", "reports", name))
		if rerr != nil {
			continue
		}
		var cand organizeReport
		if jerr := json.Unmarshal(raw, &cand); jerr != nil {
			logf("loadLastOrganizeReport unmarshal name=%s error=%s", name, jerr)
			continue
		}
		if cand.UID != uid {
			continue // 其他用户的报告：不回放，防文件路径泄露（Critical [95]）
		}
		// 旧版落盘报告的空列表可能是 JSON null（反序列化为 nil slice）：回放前兜底为空切片，前端 .length 不崩
		normalizeReportLists(&cand)
		return cand, true
	}
	return rep, false
}

// apiOrganizePreview 预览端点：同样后台扫描（几万张分钟级，同步 HTTP 必超时），202 立即返回，
// 结果经 status 的 phase=preview_done + preview 字段取回；running 时 409。
func (s *server) apiOrganizePreview(w http.ResponseWriter, r *http.Request) {
	var opts organizeOptions
	if err := decodeBody(r, &opts); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := os.Stat(opts.Root)
	if err != nil || !st.IsDir() {
		if msg := accessDeniedText(err); msg != "" {
			writeError(w, http.StatusForbidden, msg)
			return
		}
		writeError(w, http.StatusNotFound, "目录不存在")
		return
	}
	if err := aclRequire(r, opts.Root, "readable"); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.organizeMu.Lock()
	if s.organizeProg.Running {
		s.organizeMu.Unlock()
		writeError(w, http.StatusConflict, "正在归类中")
		return
	}
	s.organizeProg = organizeProgress{Running: true, Phase: "previewing", UID: uid}
	s.organizeMu.Unlock()
	go s.runOrganizePreview(opts)
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true})
}

// runOrganizePreview 预览后台任务：产出聚合预览结果后停在 preview_done（running 清零）。
func (s *server) runOrganizePreview(opts organizeOptions) {
	defer func() {
		s.organizeMu.Lock()
		s.organizeProg.Running = false
		s.organizeMu.Unlock()
	}()
	plan, err := planOrganize(opts, time.Now(), func(done, total int) {
		s.organizeMu.Lock()
		s.organizeProg.Done, s.organizeProg.Total = done, total
		s.organizeMu.Unlock()
	})
	if err != nil {
		logf("organize preview plan error=%s", err)
		s.organizeMu.Lock()
		s.organizeProg.Phase = "error"
		s.organizeMu.Unlock()
		return
	}
	res := buildPreviewResult(filepath.Clean(opts.Root), plan)
	s.organizeMu.Lock()
	s.organizeProg.Phase = "preview_done"
	s.organizeProg.Preview = &res
	s.organizeMu.Unlock()
}

// apiOrganizeExecute 执行端点：启动三重校验（前缀合法、无同前缀遗留目录、根目录可写）后
// 起 goroutine 立即返回 operation_id；running 时 409。
func (s *server) apiOrganizeExecute(w http.ResponseWriter, r *http.Request) {
	var opts organizeOptions
	if err := decodeBody(r, &opts); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := os.Stat(opts.Root)
	if err != nil || !st.IsDir() {
		if msg := accessDeniedText(err); msg != "" {
			writeError(w, http.StatusForbidden, msg)
			return
		}
		writeError(w, http.StatusNotFound, "目录不存在")
		return
	}
	if opts.Prefix == "" || strings.ContainsAny(opts.Prefix, "/\\"+organizeSep) {
		writeError(w, http.StatusBadRequest, "前缀不能为空，且不能包含路径分隔符或 \\x1f")
		return
	}
	if opts.SmallDirMin < 0 || opts.SmallDirMin > 100000 {
		writeError(w, http.StatusBadRequest, "小目录最小值须在 0-100000 之间")
		return
	}
	entries, err := os.ReadDir(opts.Root)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取目录失败："+err.Error())
		return
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), opts.Prefix) {
			writeError(w, http.StatusBadRequest, "前缀与前次整理冲突，请换前缀或先处理遗留")
			return
		}
	}
	if err := aclRequire(r, opts.Root, "writable"); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.organizeMu.Lock()
	if s.organizeProg.Running {
		s.organizeMu.Unlock()
		writeError(w, http.StatusConflict, "正在归类中")
		return
	}
	opID := newOperationID()
	s.organizeProg = organizeProgress{Running: true, Phase: "scanning", UID: uid}
	s.organizeOpID = opID
	s.organizeMu.Unlock()
	saveOrganizeSettingsLogged(organizeSettings{Prefix: opts.Prefix, Template: opts.Template, Recursive: opts.Recursive, Signals: opts.Signals, CleanEmptyDirs: opts.CleanEmptyDirs, MergeSmallDirs: opts.MergeSmallDirs, SmallDirMin: opts.SmallDirMin}) // 本次归档使用的配置落盘，下次进入沿用（失败只记日志不阻断）
	go s.runOrganizeExecute(opID, opts, uid)
	writeJSON(w, http.StatusAccepted, map[string]any{"operation_id": opID})
}

// runOrganizeExecute 执行后台任务：plan → 逐项（批内同内容判重 → 残局闭环 → uniqueDest → 目录权限预检 → moveFileSafe）→ 批次文件逐项追加，
// 外部并发故障（源消失/目标目录被外部删）逐项容错计 Failed 不中断整批；cancel 经 context 在每项移动前检查，
// 被取消则保留已完成项、failed_list 记一条「剩余 N 项」汇总行；完成后报告落盘。
func (s *server) runOrganizeExecute(opID string, opts organizeOptions, uid int) {
	defer func() {
		s.organizeMu.Lock()
		s.organizeProg.Running = false
		s.organizeCancel = nil
		s.organizeMu.Unlock()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	s.organizeMu.Lock()
	s.organizeCancel = cancel
	s.organizeProg.UID = uid // progress 归属随执行统一落定（端点路径已置同值，幂等；直调路径由此补上）
	s.organizeMu.Unlock()
	defer cancel()

	plan, err := planOrganize(opts, time.Now(), func(done, total int) {
		s.organizeMu.Lock()
		s.organizeProg.Done, s.organizeProg.Total = done, total
		s.organizeMu.Unlock()
	})
	if err != nil {
		logf("organize execute plan error op=%s error=%s", opID, err)
		s.organizeMu.Lock()
		s.organizeProg.Phase = "error"
		s.organizeMu.Unlock()
		return
	}
	histPath := organizeHistoryPath(opID)
	if err := os.MkdirAll(filepath.Dir(histPath), 0o755); err != nil {
		logf("organize mkdir history error op=%s error=%s", opID, err)
		s.organizeMu.Lock()
		s.organizeProg.Phase = "error"
		s.organizeMu.Unlock()
		return
	}
	rep := newOrganizeReport()
	rep.UID = uid                        // 报告持久化发起用户：batches/undo/status 回放按它做归属隔离（Critical [95]）
	probeCache := make(map[string]error) // 目录预检缓存：同一目录（源父/目标）整批只探测一次，含失败结果
	rep.DupSkipped = len(plan.Duplicates)
	for _, dup := range plan.Duplicates {
		rep.DupList = append(rep.DupList, fmt.Sprintf("%s 与 %s 内容相同，已跳过移动", dup.From, dup.To))
	}
	total := len(plan.Items)
	s.organizeMu.Lock()
	s.organizeProg.Phase = "moving"
	s.organizeProg.Total = total
	s.organizeProg.Done = 0
	s.organizeMu.Unlock()
	movedFroms := make([]string, 0, total) // 已成功移动项的源路径（清理空目录按源目录集合判定，dup 跳过项未搬走、其目录非空自然删不掉，混入无害）
	for i, it := range plan.Items {
		if ctx.Err() != nil {
			rep.Cancelled = true // 取消不属于失败：独立标记，报告标题不再出现「失败 0」与取消明细自相矛盾
			rep.FailedList = append(rep.FailedList, fmt.Sprintf("被用户取消，剩余 %d 项未处理", total-i))
			break
		}
		if msg := s.organizeMoveOne(histPath, it, &rep, probeCache); msg != "" {
			rep.Failed++
			rep.FailedList = append(rep.FailedList, msg)
		} else {
			movedFroms = append(movedFroms, it.From)
		}
		s.organizeMu.Lock()
		s.organizeProg.Done = i + 1
		s.organizeMu.Unlock()
	}
	// 收尾（finishing）：并小目录 + 清理空目录。被取消的批次跳过——移动只做了一部分，
	// 目录的实际文件分布与完整归档不符，此时合并/清理都可能与用户预期偏离，保守不动。
	if !rep.Cancelled {
		root := filepath.Clean(opts.Root)
		if opts.MergeSmallDirs {
			s.organizeMergeSmallDirs(ctx, root, opts, histPath, &rep, probeCache)
		}
		if opts.CleanEmptyDirs && ctx.Err() == nil {
			s.setOrganizePhase("finishing")
			rep.Cleaned = organizeCleanEmptyDirs(root, movedFroms)
		}
	}
	if err := writeOrganizeReport(opID, rep); err != nil {
		logf("organize report write error op=%s error=%s", opID, err)
	}
	s.organizeMu.Lock()
	s.organizeProg.Phase = "done"
	s.organizeProg.Report = &rep
	s.organizeMu.Unlock()
}

// ---------- 移动前目录权限预检（fix round 4：把「copy 成功删源失败」残局扼杀在产生之前） ----------

// organizeDirProbe 目录级探测函数（包级 var 便于测试注入 stub）：在 dir 下创建一个随机名探测文件
// （.kkprobe-<随机>，避开 .kkpart/.tmp 语义、以 . 开头属隐藏条目）、写入一字节后删除——能删的前提是能建，
// 一次校验「可创建、可删除」；任一步失败即返回错误（失败路径尽力清理自己创建的探测文件）。
var organizeDirProbe = func(dir string) error {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("随机源不可用: %w", err)
	}
	name := filepath.Join(dir, fmt.Sprintf(".kkprobe-%x", raw))
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, werr := f.Write([]byte{'p'}); werr != nil {
		_ = f.Close()
		_ = os.Remove(name) // 失败时尽力清理自己
		return werr
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(name)
		return cerr
	}
	if rerr := os.Remove(name); rerr != nil {
		return fmt.Errorf("探测文件删除失败 %s: %w", name, rerr) // 能建不能删：删源环节同样会失败
	}
	return nil
}

// probeDirCached 按目录缓存探测结果（含失败——目录权限状态短期内不变，失败缓存住可让整批少踩同名坑），
// 同一目录整批只探测一次；cache 为 nil 时直接探测不缓存。
func probeDirCached(cache map[string]error, dir string) error {
	if cache == nil {
		return organizeDirProbe(dir)
	}
	if err, ok := cache[dir]; ok {
		return err
	}
	err := organizeDirProbe(dir)
	cache[dir] = err
	return err
}

// organizeMoveOne 处理单个计划项：分隔符校验 → 批内同内容同名判重 → 跨卷残局闭环 → 建目标目录 →
// 目录权限预检 → moveFileSafe，成功（含残局闭环）后追加批次文件一行并累加 Moved/Pending；
// 失败返回错误描述（空串表示成功）。
// 分隔符校验必须先于一切会写批次行的分支（含残局闭环）：文件名含 \x1f 在 Linux 上合法，若闭环分支先记行，
// undo 解析批次时 From 被截断、还原到错误路径（审查 [85]）。
// 判重必须先于残局闭环：plan 的冲突预判只看得到 plan 之前已存在的目标，同批两个子目录各有一份同内容同名文件
// 时会双双进 items——第二项执行时目标名已被本批先行移入的第一份占用，若不先判重，会被残局闭环误当
// 「跨卷 copy 残留」删源，或被 uniqueDest 加序号在目标目录留双份，两者都违反
// 「同内容冲突 100% 留原地并计数」的验收条款。
func (s *server) organizeMoveOne(histPath string, it organizeItem, rep *organizeReport, probeCache map[string]error) string {
	if strings.Contains(it.From, organizeSep) || strings.Contains(it.To, organizeSep) {
		return fmt.Sprintf("%s: 路径含批次分隔符 \\x1f，已跳过移动", it.From)
	}
	dst := uniqueDest(it.To)
	if dst != it.To && sameFileContent(it.From, it.To) {
		// 与已占位目标内容全同的第二份：留原地不移动不删除（零删除铁律），计入 dup_skipped 与重复清单
		//（格式与 plan 级重复一致）；不同内容才继续走序号移动。
		rep.DupSkipped++
		rep.DupList = append(rep.DupList, fmt.Sprintf("%s 与 %s 内容相同，已跳过移动", it.From, it.To))
		return ""
	}
	done, err := resolveStaleCopy(it.From, it.To)
	if err != nil {
		return fmt.Sprintf("%s: 跨卷残局检查失败: %v", it.From, err)
	}
	if done { // 上次中断残局已闭环（源已删、目标完好）：视作完成并照记批次行
		rep.Moved++
		s.appendOrganizeHistoryLogged(histPath, it.From, it.To)
		return ""
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Sprintf("%s: 创建目标目录失败: %v", filepath.Dir(dst), err)
	}
	// 权限预检（用户裁定）：源父目录与目标目录各做一次「创建+删除」探测（按目录缓存），失败即整项计
	// Failed、不执行移动——目录来自系统弹窗选择本就不跨卷，把「copy 成功删源失败」的残局扼杀在产生之前；
	// 万一残局仍产生（探测通过后文件才被锁），不做自动闭环，重跑经重复清单由用户勾选移入回收站人工闭环。
	if err := probeDirCached(probeCache, filepath.Dir(it.From)); err != nil {
		return fmt.Sprintf("%s: 源目录无法删除文件（权限不足）: %v", filepath.Dir(it.From), err)
	}
	if err := probeDirCached(probeCache, filepath.Dir(dst)); err != nil {
		return fmt.Sprintf("%s: 目标目录无法写入: %v", filepath.Dir(dst), err)
	}
	if err := moveFileSafe(it.From, dst); err != nil {
		return fmt.Sprintf("%s -> %s: %v", it.From, dst, err)
	}
	rep.Moved++
	if it.Source == "pending" {
		rep.Pending++
	}
	s.appendOrganizeHistoryLogged(histPath, it.From, dst)
	return ""
}

// appendOrganizeHistoryLogged 追加批次行，失败只记日志（此时文件已完成移动，不能因审计写失败回滚）。
func (s *server) appendOrganizeHistoryLogged(histPath, from, to string) {
	if err := appendOrganizeHistory(histPath, from, to); err != nil {
		logf("organize history append error path=%s error=%s", histPath, err)
	}
}

// ---------- 归档收尾：并小目录 + 清理空目录（执行主循环之后、报告落盘之前） ----------

// organizeDestSeg 判断 root 一级目录名是否为「前缀+日期段」的归档产物目录：去前缀后为长度匹配
// 模板的纯数字段（year=4 / month=6 / day=8）。是则返回该日期段（字典序即日期序，供排序），否则返回空串。
func organizeDestSeg(name, prefix, template string) string {
	if !strings.HasPrefix(name, prefix) {
		return ""
	}
	seg := name[len(prefix):]
	want := 6
	switch template {
	case "day":
		want = 8
	case "year":
		want = 4
	}
	if len(seg) != want {
		return ""
	}
	for _, c := range seg {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return seg
}

// dirFileCount 数目录下的直接文件数（不递归、不含子目录）。
func dirFileCount(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			n++
		}
	}
	return n, nil
}

// organizeMergeSmallDirs 并小目录收尾：把 root 一级「前缀+日期段」产物目录中直接文件数低于 min 的目录，
// 按日期顺序顺延并入其后第一个达标目录（如 1 张、2 张的小目录会一直并到后面第一个 ≥min 的目录）；
// 尾部没有达标目录时并入最后一个产物目录。逐文件移动并写批次行——undo 倒序还原时 MkdirAll 会自动
// 重建被删的小目录，整批（归档+合并）可完整还原。同名冲突 uniqueDest 加序号、同内容同名跳过留原地
// （零删除铁律，此时小目录剩尾巴、os.Remove 自然失败不删）；子目录不参与合并（留原地）。
// 该阶段在移动完成后按实际分布进行，预览不可见。ctx 取消即停，剩余项不处理。
func (s *server) organizeMergeSmallDirs(ctx context.Context, root string, opts organizeOptions, histPath string, rep *organizeReport, probeCache map[string]error) {
	min := opts.SmallDirMin
	if min <= 0 {
		min = 10
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		rep.Failed++ // 执行失败须计数：否则报告标题「失败 0」与失败明细、完成 toast 成功分支自相矛盾
		rep.FailedList = append(rep.FailedList, "并小目录：读取根目录失败 "+err.Error())
		return
	}
	var dirs []string // 产物目录路径，按名（即日期）升序
	for _, e := range entries {
		if e.IsDir() && organizeDestSeg(e.Name(), opts.Prefix, opts.Template) != "" {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	sort.Strings(dirs)
	counts := make(map[string]int, len(dirs))
	readable := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		if n, cerr := dirFileCount(d); cerr == nil {
			counts[d] = n
			readable[d] = true
		} // 读不了的目录不参与合并（不确定时不动）；接收目录读不了同样整段跳过，保守放弃该段合并
	}
	// 分段顺延：连续小目录并入其后第一个达标目录；尾部无达标目录时并入最后一个可读产物目录
	type mergePair struct{ src, dst string }
	var plan []mergePair
	var pending []string
	for _, d := range dirs {
		if !readable[d] {
			continue
		}
		if counts[d] >= min {
			for _, p := range pending {
				plan = append(plan, mergePair{p, d})
			}
			pending = nil
		} else {
			pending = append(pending, d)
		}
	}
	if len(pending) > 0 {
		last := ""
		for _, d := range dirs {
			if readable[d] {
				last = d
			}
		}
		for _, p := range pending {
			if p != last { // 最后一个目录可能在 pending 中：自己是接收者，不再并自己
				plan = append(plan, mergePair{p, last})
			}
		}
	}
	total := 0
	for _, mp := range plan {
		total += counts[mp.src]
	}
	s.organizeMu.Lock()
	s.organizeProg.Phase = "finishing"
	s.organizeProg.Total = total
	s.organizeProg.Done = 0
	s.organizeMu.Unlock()
	done := 0
	for _, mp := range plan {
		fentries, ferr := os.ReadDir(mp.src)
		if ferr != nil {
			rep.Failed++
			rep.FailedList = append(rep.FailedList, fmt.Sprintf("并小目录：读取 %s 失败: %v", mp.src, ferr))
			continue
		}
		for _, fe := range fentries {
			if fe.IsDir() {
				continue
			}
			if ctx.Err() != nil {
				rep.Cancelled = true
				rep.FailedList = append(rep.FailedList, fmt.Sprintf("并小目录被用户取消，剩余文件未合并（已合并 %d 个）", rep.Merged))
				s.organizeMu.Lock()
				s.organizeProg.Done = done
				s.organizeMu.Unlock()
				return
			}
			from := filepath.Join(mp.src, fe.Name())
			to := filepath.Join(mp.dst, fe.Name())
			if strings.Contains(from, organizeSep) || strings.Contains(to, organizeSep) {
				rep.Failed++
				rep.FailedList = append(rep.FailedList, fmt.Sprintf("%s: 路径含批次分隔符 \\x1f，已跳过合并", from))
				continue
			}
			dst := uniqueDest(to)
			if dst != to && sameFileContent(from, to) {
				rep.DupSkipped++ // 与 organizeMoveOne 同语义：同内容同名第二份留原地不移动不删除
				rep.DupList = append(rep.DupList, fmt.Sprintf("%s 与 %s 内容相同，已跳过合并", from, to))
				continue
			}
			if err := probeDirCached(probeCache, mp.src); err != nil {
				rep.Failed++
				rep.FailedList = append(rep.FailedList, fmt.Sprintf("%s: 源目录无法删除文件（权限不足）: %v", mp.src, err))
				continue
			}
			if err := moveFileSafe(from, dst); err != nil {
				rep.Failed++
				rep.FailedList = append(rep.FailedList, fmt.Sprintf("合并 %s -> %s: %v", from, dst, err))
				continue
			}
			rep.Merged++
			s.appendOrganizeHistoryLogged(histPath, from, dst)
			done++
			s.organizeMu.Lock()
			s.organizeProg.Done = done
			s.organizeMu.Unlock()
		}
		os.Remove(mp.src) // 搬空则删；非空（dup 跳过/失败残留/外部子目录）自然失败忽略
	}
}

// organizeCleanEmptyDirs 清理空目录收尾：以本批成功移动项的源目录为准，自底向上删除变空的目录
// （含其变空的父级链，到 root 为止、绝不删 root 本身）。os.Remove 只删得动空目录，非空自然失败跳过，
// 因此用户树中有内容的目录、归档产物目录（不在源目录集合中）均不受影响。返回删除的目录数。
func organizeCleanEmptyDirs(root string, froms []string) int {
	dirs := make(map[string]bool)
	for _, f := range froms {
		for d := filepath.Dir(filepath.Clean(f)); len(d) > len(root); d = filepath.Dir(d) {
			dirs[d] = true
		}
	}
	list := make([]string, 0, len(dirs))
	for d := range dirs {
		list = append(list, d)
	}
	sep := string(os.PathSeparator)
	sort.Slice(list, func(i, j int) bool { return strings.Count(list[i], sep) > strings.Count(list[j], sep) }) // 深的先删，父目录才有机会变空
	n := 0
	for _, d := range list {
		if os.Remove(d) == nil {
			n++
		}
	}
	return n
}

// apiOrganizeStatus 状态轮询端点：running 时返回实时进度；无有效内存态时回放最近一次落盘报告。
// 回放条件：从未跑过任务（Phase 空串），或完成态但 Report/Undo 均空（历史遗留形态，保证强退重进报告卡片可见）；
// execute/undo 完成态 Report/Undo 非空，走内存态不经回放。
// 归属隔离（Critical [95]）：进度态/落盘报告属其他用户时，只回 running/phase/done/total 进度骨架
// （互斥提示语义仍真），Report/Preview/Undo 详情含其他用户文件路径，一律不返回；回放也只回放当前用户的报告。
func (s *server) apiOrganizeStatus(w http.ResponseWriter, r *http.Request) {
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.organizeMu.Lock()
	prog := s.organizeProg
	idleFresh := !s.organizeProg.Running && (s.organizeProg.Phase == "" || (s.organizeProg.Phase == "done" && s.organizeProg.Report == nil && s.organizeProg.Undo == nil))
	s.organizeMu.Unlock()
	if prog.UID != 0 && prog.UID != uid { // UID=0 为零值进度态（进程刚启/开发态匿名），无归属可言，不遮蔽
		prog.Report, prog.Preview, prog.Undo = nil, nil, nil
		writeJSON(w, http.StatusOK, prog)
		return
	}
	if idleFresh {
		if rep, ok := loadLastOrganizeReport(uid); ok {
			prog.Report = &rep
			prog.Phase = "done"
		}
	}
	writeJSON(w, http.StatusOK, prog)
}

// apiOrganizeCancel 取消端点：通知执行 goroutine 在下一项移动前停止（已完成项保留）；
// 无任务在跑时静默返回 cancelled=false，与 status 一样不参与 409 互斥。
// 归属隔离（Critical [95]）：只能取消自己发起的任务，他人任务 403。
func (s *server) apiOrganizeCancel(w http.ResponseWriter, r *http.Request) {
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.organizeMu.Lock()
	cancel := s.organizeCancel
	ownerUID := s.organizeProg.UID
	s.organizeMu.Unlock()
	if cancel == nil {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": false})
		return
	}
	if ownerUID != uid {
		writeError(w, http.StatusForbidden, "无权取消其他用户的任务")
		return
	}
	cancel()
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
}

// ---------- 批次列表 + undo 还原（Task 8） ----------

// organizeBatchEntry batches 列表单条：一个历史批次文件的摘要。
type organizeBatchEntry struct {
	OperationID string          `json:"operation_id"`
	Mtime       int64           `json:"mtime"`     // 批次文件修改时间（Unix 秒）
	Lines       int             `json:"lines"`     // 有效对数（含 \x1f 分隔符的行）
	BadLines    int             `json:"bad_lines"` // 外部编辑损坏的行数（无 \x1f 分隔符，不计入 lines）
	Report      *organizeReport `json:"report"`    // 对应执行报告（读不到时为 null）
}

// organizeUndoResult undo 还原结果计数与明细（经 status 的 undo 字段返回）。
type organizeUndoResult struct {
	Restored          int      `json:"restored"`            // 成功还原对数
	SkippedNewMissing int      `json:"skipped_new_missing"` // 新路径已不存在（外部已动过）而跳过的对数
	SkippedSrcTaken   int      `json:"skipped_src_taken"`   // 原路径已被占用（绝不覆盖）而跳过的对数
	Failed            int      `json:"failed"`              // 还原移动失败的对数
	CleanedDirs       int      `json:"cleaned_dirs"`        // 还原后顺手清理掉的空产物目录数（旧客户端无此键按 0 显示）
	Cancelled         bool     `json:"cancelled"`           // 是否被用户取消中断
	BatchKept         bool     `json:"batch_kept"`          // 有跳过/失败/取消时批次文件保留剩余行（还原线索不丢）
	Detail            []string `json:"detail"`              // 未还原明细（跳过 + 失败 + 取消，中文描述行）
}

// organizeHistPair 批次文件单行解析结果：From=原路径、To=新路径；OK=false 为外部编辑损坏的行（仅保留 Raw 原文）。
type organizeHistPair struct {
	From string
	To   string
	Raw  string
	OK   bool
}

// apiOrganizeBatches 批次列表端点：列 history/*.txt 摘要（行数容错解析 + 附带报告），按 mtime 倒序；
// history 目录尚不存在（从未执行过）时返回空列表而非错误。
// 归属隔离（Critical [95]）：只列当前用户的批次——报告读不到或归属 uid 不符（含 uid=0 的旧版报告）的条目整体跳过，
// 不向其他用户暴露批次存在性与文件路径。
func (s *server) apiOrganizeBatches(w http.ResponseWriter, r *http.Request) {
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	dir := filepath.Join(pkgVar, "organize", "history")
	entries, err := os.ReadDir(dir)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"batches": []organizeBatchEntry{}})
		return
	}
	expireBefore := time.Now().Add(-organizeBatchRetention)
	batches := []organizeBatchEntry{} // 非 nil：空列表返回 batches:[] 而非 null（与上方错误分支的空切片响应一致）
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".txt") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		// 30 天保留期（用户裁定）：过期批次连同报告一并清理（服务自身元数据，非用户文件），
		// 过期即放弃该批还原线索——批次只在列表中出现，清掉后无从发起 undo
		if info.ModTime().Before(expireBefore) {
			if rerr := os.Remove(filepath.Join(dir, e.Name())); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				logf("organize batch expire remove error file=%s error=%s", e.Name(), rerr)
			}
			if rerr := os.Remove(organizeReportPath(strings.TrimSuffix(e.Name(), ".txt"))); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				logf("organize batch expire remove report error file=%s error=%s", e.Name(), rerr)
			}
			continue
		}
		opID := strings.TrimSuffix(e.Name(), ".txt")
		// 归属判定以落盘报告为准：报告缺失/损坏/uid 不符的批次不属于当前用户，整条不列（也无法被本用户 undo）
		var owner organizeReport
		owned := false
		if raw, rerr := os.ReadFile(organizeReportPath(opID)); rerr == nil {
			if json.Unmarshal(raw, &owner) == nil && owner.UID == uid {
				normalizeReportLists(&owner)
				owned = true
			}
		}
		if !owned {
			continue
		}
		entry := organizeBatchEntry{OperationID: opID, Mtime: info.ModTime().Unix()}
		if raw, rerr := os.ReadFile(filepath.Join(dir, e.Name())); rerr == nil {
			for _, ln := range strings.Split(string(raw), "\n") {
				ln = strings.TrimRight(ln, "\r") // 外部编辑器 CRLF 容错
				if ln == "" {
					continue // 空行跳过
				}
				if strings.Contains(ln, organizeSep) {
					entry.Lines++
				} else {
					entry.BadLines++ // 外部编辑损坏的行：不计入 lines 但可感知
				}
			}
		}
		entry.Report = &owner
		batches = append(batches, entry)
	}
	sort.Slice(batches, func(i, j int) bool { return batches[i].Mtime > batches[j].Mtime })
	writeJSON(w, http.StatusOK, map[string]any{"batches": batches})
}

// apiOrganizeBatchDelete 删除历史批次端点：删除批次文件与落盘报告（服务自身元数据，非用户文件），
// 删除即放弃该批次的还原线索（前端须二次确认明示）。归属校验与 undo 同语义：批次不存在 404、
// 报告缺失/损坏/uid 不符 403；running 期间 409（防止删掉 undo 完成时正要回写的批次文件）。
func (s *server) apiOrganizeBatchDelete(w http.ResponseWriter, r *http.Request, opID string) {
	if opID == "" || strings.ContainsAny(opID, `/\`) {
		writeError(w, http.StatusBadRequest, "操作 ID 非法")
		return
	}
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.organizeMu.Lock()
	if s.organizeProg.Running {
		s.organizeMu.Unlock()
		writeError(w, http.StatusConflict, "正在归类中")
		return
	}
	if _, serr := os.Stat(organizeHistoryPath(opID)); serr != nil {
		s.organizeMu.Unlock()
		writeError(w, http.StatusNotFound, "批次不存在")
		return
	}
	repRaw, rerr := os.ReadFile(organizeReportPath(opID))
	if rerr != nil {
		s.organizeMu.Unlock()
		writeError(w, http.StatusForbidden, "批次缺少归属信息，拒绝删除")
		return
	}
	var rep organizeReport
	if json.Unmarshal(repRaw, &rep) != nil || rep.UID == 0 || rep.UID != uid {
		s.organizeMu.Unlock()
		writeError(w, http.StatusForbidden, "无权删除其他用户的批次")
		return
	}
	s.organizeMu.Unlock()
	if err := os.Remove(organizeHistoryPath(opID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusInternalServerError, "删除批次文件失败："+err.Error())
		return
	}
	if err := os.Remove(organizeReportPath(opID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusInternalServerError, "删除批次报告失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "operation_id": opID})
}

// apiOrganizeUndo undo 端点：可能几千对移动，同步 HTTP 必超时——与 preview/execute 同机制，
// 起 goroutine 立即返回 202，结果经 status 轮询（phase=undoing → done，undo 字段取结果计数与明细）。
// undo 期间 running=true：preview/execute/再次 undo 全部 409；cancel 复用 organizeCancel 机制。
// 归属校验（Critical [95]，取代早前「单用户 NAS 不做逐路径 ACL」的取舍）：还原以落盘报告持久化的
// 发起用户 uid 为准——报告缺失或归属不符一律 403 拒绝，任意登录用户不能还原他人批次。
func (s *server) apiOrganizeUndo(w http.ResponseWriter, r *http.Request, opID string) {
	if opID == "" || strings.ContainsAny(opID, `/\`) {
		writeError(w, http.StatusBadRequest, "操作 ID 非法")
		return
	}
	uid, err := currentUID(r)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.organizeMu.Lock()
	if s.organizeProg.Running {
		s.organizeMu.Unlock()
		writeError(w, http.StatusConflict, "正在归类中")
		return
	}
	// 归属校验（锁内与 running/批次检查同一临界区）：批次须存在，且落盘报告归属当前用户
	st, err := os.Stat(organizeHistoryPath(opID))
	if err != nil || st.IsDir() {
		s.organizeMu.Unlock()
		writeError(w, http.StatusNotFound, "批次不存在")
		return
	}
	repRaw, rerr := os.ReadFile(organizeReportPath(opID))
	if rerr != nil {
		s.organizeMu.Unlock()
		writeError(w, http.StatusForbidden, "批次缺少归属信息，拒绝还原")
		return
	}
	var rep organizeReport
	if json.Unmarshal(repRaw, &rep) != nil || rep.UID == 0 || rep.UID != uid {
		s.organizeMu.Unlock()
		writeError(w, http.StatusForbidden, "无权还原其他用户的批次")
		return
	}
	s.organizeProg = organizeProgress{Running: true, Phase: "undoing", UID: uid}
	s.organizeOpID = opID
	s.organizeMu.Unlock()
	go s.runOrganizeUndo(opID)
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "operation_id": opID})
}

// runOrganizeUndo undo 后台任务：读批次文件 → 倒序逐对还原（后移的先还原——与文件系统状态兼容性最好，
// 子目录重建场景下避免父目录占用顺序问题）→ 按结果删/留批次与报告：零跳过零失败零取消才删除
// （批次/报告是服务自身元数据），否则把未还原的行（新路径仍存在的）重写回批次文件、报告保留，
// 绝不静默丢弃用户的还原线索。cancel 经 context 逐对前检查，未处理对照常保留在批次文件。
func (s *server) runOrganizeUndo(opID string) {
	defer func() {
		s.organizeMu.Lock()
		s.organizeProg.Running = false
		s.organizeCancel = nil
		s.organizeMu.Unlock()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	s.organizeMu.Lock()
	s.organizeCancel = cancel
	s.organizeMu.Unlock()
	defer cancel()

	histPath := organizeHistoryPath(opID)
	raw, err := os.ReadFile(histPath)
	if err != nil {
		logf("organize undo read history error op=%s error=%s", opID, err)
		s.organizeMu.Lock()
		s.organizeProg.Phase = "error"
		s.organizeMu.Unlock()
		return
	}
	var pairs []organizeHistPair
	for _, ln := range strings.Split(string(raw), "\n") {
		ln = strings.TrimRight(ln, "\r")
		if ln == "" {
			continue
		}
		if i := strings.Index(ln, organizeSep); i >= 0 {
			pairs = append(pairs, organizeHistPair{From: ln[:i], To: ln[i+len(organizeSep):], Raw: ln, OK: true})
		} else {
			pairs = append(pairs, organizeHistPair{Raw: ln}) // 坏行不属于任何对，回写时原样保留不丢数据
		}
	}
	res := organizeUndoResult{Detail: []string{}} // Detail 非 nil：全成功时 status 返回 detail:[] 而非 null，前端 .length 不崩（Critical [95]）
	keep := make([]bool, len(pairs))              // 回写批次文件时保留的行（保持原文件顺序）
	toDirs := make(map[string]bool)               // 还原成功对的 To 父目录（归档产物目录）：循环结束后清理被搬空的
	s.organizeMu.Lock()
	s.organizeProg.Total = len(pairs)
	s.organizeProg.Done = 0
	s.organizeMu.Unlock()
	for i := len(pairs) - 1; i >= 0; i-- {
		p := pairs[i]
		s.organizeMu.Lock()
		s.organizeProg.Done++
		s.organizeMu.Unlock()
		if !p.OK {
			keep[i] = true
			continue
		}
		if ctx.Err() != nil {
			res.Cancelled = true
			res.Detail = append(res.Detail, fmt.Sprintf("被用户取消，剩余 %d 对未处理", i+1))
			for j := i; j >= 0; j-- {
				keep[j] = true // 未处理对全部保留
			}
			break
		}
		if _, err := os.Lstat(p.To); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				res.SkippedNewMissing++ // 外部已动过：该对线索随文件消失，不再保留
				res.Detail = append(res.Detail, fmt.Sprintf("新路径已不存在（外部已动过），无需还原: %s", p.To))
				continue
			}
			res.Failed++
			res.Detail = append(res.Detail, fmt.Sprintf("检查新路径失败 %s: %v", p.To, err))
			keep[i] = true
			continue
		}
		if _, err := os.Lstat(p.From); err == nil {
			res.SkippedSrcTaken++ // 零覆盖铁律：原路径被占用绝不覆盖
			res.Detail = append(res.Detail, fmt.Sprintf("原路径已被占用，绝不覆盖，文件保留在: %s", p.To))
			keep[i] = true
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			res.Failed++
			res.Detail = append(res.Detail, fmt.Sprintf("检查原路径失败 %s: %v", p.From, err))
			keep[i] = true
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p.From), 0o755); err != nil {
			res.Failed++
			res.Detail = append(res.Detail, fmt.Sprintf("重建原目录失败 %s: %v", filepath.Dir(p.From), err))
			keep[i] = true
			continue
		}
		if err := moveFileSafe(p.To, p.From); err != nil {
			res.Failed++
			res.Detail = append(res.Detail, fmt.Sprintf("还原失败 %s -> %s: %v", p.To, p.From, err))
			keep[i] = true
			continue
		}
		res.Restored++
		toDirs[filepath.Dir(p.To)] = true
	}
	// 还原收尾：被搬空的归档产物目录（KK202605、「前缀待归类」等，To 的父目录只会是它们）顺手清理，
	// os.Remove 只删得动空目录——仍有文件（跳过/失败/外部新放入）的目录自然删不掉，无需逐一判空。
	for d := range toDirs {
		if os.Remove(d) == nil {
			res.CleanedDirs++
		}
	}
	var buf strings.Builder
	for i, p := range pairs {
		if keep[i] {
			buf.WriteString(p.Raw + "\n")
		}
	}
	if (res.SkippedNewMissing == 0 && res.SkippedSrcTaken == 0 && res.Failed == 0 && !res.Cancelled) || buf.Len() == 0 {
		// 零跳过零失败，或剩余无任何保留行（如全部为新路径已消失的跳过对——已无可还原内容，
		// 避免留下 0 字节批次文件永久挂在 batches 列表）：批次与报告均已完成使命，安全删除（服务自身元数据，非用户文件）
		if err := os.Remove(histPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logf("organize undo remove history error op=%s error=%s", opID, err)
		}
		if err := os.Remove(organizeReportPath(opID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logf("organize undo remove report error op=%s error=%s", opID, err)
		}
	} else {
		// 原子重写：先写同目录临时名再 os.Rename 转正——直接 O_TRUNC 覆盖原文件在崩溃/写半失败时
		// 会丢掉全部剩余还原线索（正中 R2 要害）；临时名写入失败时原批次文件仍完好，线索不丢
		res.BatchKept = true
		tmp := histPath + ".tmp"
		if err := os.WriteFile(tmp, []byte(buf.String()), 0o644); err != nil {
			logf("organize undo write history tmp error op=%s error=%s", opID, err)
		} else if err := os.Rename(tmp, histPath); err != nil {
			_ = os.Remove(tmp) // 转正失败清理临时件；原批次文件仍完好
			logf("organize undo rename history tmp error op=%s error=%s", opID, err)
		}
	}
	s.organizeMu.Lock()
	s.organizeProg.Phase = "done"
	s.organizeProg.Undo = &res
	s.organizeMu.Unlock()
}
