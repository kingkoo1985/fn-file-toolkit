package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// allSignals 全信号链勾选的常用信号集。
func allSignals() organizeSignals {
	return organizeSignals{Exif: true, Video: true, Filename: true, Dirname: true, Mtime: true}
}

// writeAgedFile 在 path 写入内容并把 atime/mtime 一并拨回 age 之前（避开 60 秒稳定期），失败即 Fatal。
func writeAgedFile(t *testing.T, path string, data []byte, age time.Duration) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	past := time.Now().Add(-age)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatalf("设置修改时间失败: %v", err)
	}
	return path
}

// planMap 把计划项按 From 路径建索引便于断言。
func planMap(items []organizeItem) map[string]organizeItem {
	m := make(map[string]organizeItem, len(items))
	for _, it := range items {
		m[it.From] = it
	}
	return m
}

// TestPlanOrganizeIntegration 覆盖主信号链场景：EXIF 源、微信文件名源、目录名继承（含嵌套最近一层）、
// EXIF 1970 脏值护栏降级、mtime 源、视频 mvhd 源、稳定期/空文件/.tmp/.kkpart/点开头隐藏文件跳过、
// KK 前缀目录不重扫、root 一级日期命名目录视为已归档区整棵排除、Recursive=false 忽略子目录、day 模板目录段。
func TestPlanOrganizeIntegration(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	now := time.Now()

	pExif := writeAgedFile(t, filepath.Join(root, "exif.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	pWechat := writeAgedFile(t, filepath.Join(root, "微信图片_20261105083147.jpg"), []byte{0xFF, 0xD8, 0xFF, 0xD9}, time.Hour) // 最小无 EXIF 的 JPEG
	pDir := writeAgedFile(t, filepath.Join(root, "album", "20260512备份", "notes.txt"), []byte("目录继承"), time.Hour)
	pNested := writeAgedFile(t, filepath.Join(root, "album", "202606", "20260701", "deep.txt"), []byte("嵌套继承"), time.Hour)
	pGuard := writeAgedFile(t, filepath.Join(root, "护栏_20260315080000.jpg"), BuildJPEGWithEXIF("1970:01:02 03:04:05"), time.Hour) // EXIF 白名单外的 1970 脏值，护栏应拦并降级 filename
	pMtime := writeAgedFile(t, filepath.Join(root, "note.txt"), []byte("无信号"), time.Hour)
	pVideo := writeAgedFile(t, filepath.Join(root, "vid.mp4"), buildMP4WithMvhd(uint64(int64(1747000000)+mp4EpochSecs)), time.Hour)
	// 稳定期与后缀排除：刚写 5 秒、空文件、.tmp/.kkpart 后缀，均不得计入任何统计
	writeAgedFile(t, filepath.Join(root, "fresh.txt"), []byte("还在写"), 5*time.Second)
	writeAgedFile(t, filepath.Join(root, "empty.txt"), nil, time.Hour)
	writeAgedFile(t, filepath.Join(root, "part.txt.tmp"), []byte("临时"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "part.txt.kkpart"), []byte("分块"), time.Hour)
	// 点开头隐藏残件（.sync 冲突副本、.DS_Store 等）：walkFiles 的 skipScanEntry 整体排除，绝不进计划绝不移动
	writeAgedFile(t, filepath.Join(root, ".sync-conflict-20260520.jpg"), []byte("同步冲突副本"), time.Hour)
	writeAgedFile(t, filepath.Join(root, ".DS_Store"), []byte("mac 元数据"), time.Hour)
	// KK 前缀目录：其内文件不得重扫（否则 inside.jpg 会与自身目标同名产生误判重）
	writeAgedFile(t, filepath.Join(root, "KK202605", "inside.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	// root 一级日期命名目录（去前缀后的归档产物形态）：已归档区整棵排除，不进计划
	writeAgedFile(t, filepath.Join(root, "202605", "done.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)

	plan, err := planOrganize(organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: allSignals()}, now, nil)
	if err != nil {
		t.Fatalf("planOrganize 出错: %v", err)
	}
	items, counts, syncHint := plan.Items, plan.Counts, plan.SyncHint
	if syncHint {
		t.Errorf("无同步目录时 syncHint 应为 false")
	}
	m := planMap(items)
	videoWant := time.Unix(1747000000, 0).Local()
	mtimeWant := now.Add(-time.Hour)
	want := []struct{ path, to, source string }{
		{pExif, filepath.Join(root, "KK202605", "exif.jpg"), "exif"},
		{pWechat, filepath.Join(root, "KK202611", "微信图片_20261105083147.jpg"), "filename"},
		{pDir, filepath.Join(root, "KK202605", "notes.txt"), "dirname"},
		{pNested, filepath.Join(root, "KK202607", "deep.txt"), "dirname"},
		{pGuard, filepath.Join(root, "KK202603", "护栏_20260315080000.jpg"), "filename"},
		{pMtime, filepath.Join(root, fmt.Sprintf("KK%04d%02d", mtimeWant.Year(), int(mtimeWant.Month())), "note.txt"), "mtime"},
		{pVideo, filepath.Join(root, fmt.Sprintf("KK%04d%02d", videoWant.Year(), int(videoWant.Month())), "vid.mp4"), "video"},
	}
	for _, w := range want {
		got, ok := m[w.path]
		if !ok {
			t.Errorf("缺少计划项: %s", w.path)
			continue
		}
		if got.To != w.to || got.Source != w.source {
			t.Errorf("%s: 计划项 = (%s, %s), want (%s, %s)", filepath.Base(w.path), got.To, got.Source, w.to, w.source)
		}
	}
	for _, p := range []string{
		filepath.Join(root, "fresh.txt"), filepath.Join(root, "empty.txt"), filepath.Join(root, "part.txt.tmp"),
		filepath.Join(root, "part.txt.kkpart"), filepath.Join(root, "KK202605", "inside.jpg"),
		filepath.Join(root, ".sync-conflict-20260520.jpg"), filepath.Join(root, ".DS_Store"),
		filepath.Join(root, "202605", "done.jpg"),
	} {
		if _, ok := m[p]; ok {
			t.Errorf("不应计入计划: %s", p)
		}
	}
	if counts.Planned != len(want) || counts.Pending != 0 || counts.Duplicates != 0 || counts.Archived != 1 {
		t.Errorf("counts = %+v, want Planned=%d Pending=0 Duplicates=0 Archived=1", counts, len(want))
	}

	// Recursive=false：子目录文件全部忽略，只处理 root 第一层平铺文件（5 个：exif/微信/护栏/mtime/video）
	plan2, err := planOrganize(organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: false, Signals: allSignals()}, now, nil)
	if err != nil {
		t.Fatalf("Recursive=false planOrganize 出错: %v", err)
	}
	items2, counts2 := plan2.Items, plan2.Counts
	m2 := planMap(items2)
	if _, ok := m2[pDir]; ok {
		t.Errorf("Recursive=false 不应包含子目录文件: %s", pDir)
	}
	if _, ok := m2[pNested]; ok {
		t.Errorf("Recursive=false 不应包含嵌套子目录文件: %s", pNested)
	}
	if _, ok := m2[pExif]; !ok {
		t.Errorf("Recursive=false 应包含第一层平铺文件: %s", pExif)
	}
	if counts2.Planned != 5 || counts2.Pending != 0 || counts2.Duplicates != 0 {
		t.Errorf("Recursive=false counts = %+v, want Planned=5 Pending=0 Duplicates=0", counts2)
	}

	// day 模板：目录段为完整日期 YYYYMMDD
	plan3, err := planOrganize(organizeOptions{Root: root, Prefix: "KK", Template: "day", Recursive: false, Signals: allSignals()}, now, nil)
	if err != nil {
		t.Fatalf("day 模板 planOrganize 出错: %v", err)
	}
	if got, ok := planMap(plan3.Items)[pExif]; !ok || got.To != filepath.Join(root, "KK20260520", "exif.jpg") {
		t.Errorf("day 模板 exif.jpg 目标应为 KK20260520/exif.jpg, got %+v", got)
	}
}

// TestPlanOrganizeSyncHint 验证同步软件检测：root 一级存在 .syncthing 或 .sync 开头的隐藏目录 → syncHint=true。
func TestPlanOrganizeSyncHint(t *testing.T) {
	now := time.Now()
	root1 := filepath.Clean(t.TempDir())
	if err := os.Mkdir(filepath.Join(root1, ".syncthing"), 0o755); err != nil {
		t.Fatalf("创建 .syncthing 失败: %v", err)
	}
	if plan, err := planOrganize(organizeOptions{Root: root1, Prefix: "KK", Template: "month", Recursive: true, Signals: allSignals()}, now, nil); err != nil || !plan.SyncHint {
		t.Errorf(".syncthing 存在时 syncHint 应为 true (err=%v, syncHint=%v)", err, plan.SyncHint)
	}
	root2 := filepath.Clean(t.TempDir())
	if err := os.Mkdir(filepath.Join(root2, ".syncArchive"), 0o755); err != nil {
		t.Fatalf("创建 .syncArchive 失败: %v", err)
	}
	if plan, err := planOrganize(organizeOptions{Root: root2, Prefix: "KK", Template: "month", Recursive: true, Signals: allSignals()}, now, nil); err != nil || !plan.SyncHint {
		t.Errorf(".sync 开头目录存在时 syncHint 应为 true (err=%v, syncHint=%v)", err, plan.SyncHint)
	}
	root3 := filepath.Clean(t.TempDir())
	writeAgedFile(t, filepath.Join(root3, "a.txt"), []byte("普通"), time.Hour)
	if plan, err := planOrganize(organizeOptions{Root: root3, Prefix: "KK", Template: "month", Recursive: true, Signals: allSignals()}, now, nil); err != nil || plan.SyncHint {
		t.Errorf("无同步目录时 syncHint 应为 false (err=%v, syncHint=%v)", err, plan.SyncHint)
	}
}

// TestPlanOrganizeDuplicates 验证冲突预判：目标同名且 size+quickHash 全同 → 计入 Duplicates 不进 items；
// 同名不同内容（同大小走哈希路径）→ 照常进 items，序号留执行期处理。
func TestPlanOrganizeDuplicates(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	now := time.Now()
	pA := writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	pB := writeAgedFile(t, filepath.Join(root, "b.jpg"), BuildJPEGWithEXIF("2026:05:21 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "KK202605", "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour) // 与源完全同内容 → Duplicates
	writeAgedFile(t, filepath.Join(root, "KK202605", "b.jpg"), BuildJPEGWithEXIF("2026:05:21 11:22:33"), time.Hour) // 同大小不同内容 → 照常进 items
	plan, err := planOrganize(organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: allSignals()}, now, nil)
	if err != nil {
		t.Fatalf("planOrganize 出错: %v", err)
	}
	items, counts := plan.Items, plan.Counts
	m := planMap(items)
	if _, ok := m[pA]; ok {
		t.Errorf("同名同内容文件应计 Duplicates、不进 items: %s", pA)
	}
	it, ok := m[pB]
	if !ok {
		t.Fatalf("同名不同内容文件应照常进 items: %s", pB)
	}
	if it.Source != "exif" || it.To != filepath.Join(root, "KK202605", "b.jpg") {
		t.Errorf("b.jpg 计划项 = (%s, %s), want (%s, exif)", it.To, it.Source, filepath.Join(root, "KK202605", "b.jpg"))
	}
	if counts.Duplicates != 1 || counts.Planned != 1 || counts.Pending != 0 {
		t.Errorf("counts = %+v, want Duplicates=1 Planned=1 Pending=0", counts)
	}
	// R1 明细：Duplicates 记第二份路径与已存在那份路径
	if len(plan.Duplicates) != 1 || plan.Duplicates[0].From != pA || plan.Duplicates[0].To != filepath.Join(root, "KK202605", "a.jpg") {
		t.Errorf("Duplicates 明细 = %+v, want From=%s To=%s", plan.Duplicates, pA, filepath.Join(root, "KK202605", "a.jpg"))
	}
}

// TestPlanOrganizeEmptyPrefix 验证 Prefix 为空串时不把全部子目录误当归档目录排除，目录段直接以日期段命名。
func TestPlanOrganizeEmptyPrefix(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	now := time.Now()
	p := writeAgedFile(t, filepath.Join(root, "album", "20260512", "note.txt"), []byte("空前缀"), time.Hour)
	plan, err := planOrganize(organizeOptions{Root: root, Prefix: "", Template: "month", Recursive: true, Signals: allSignals()}, now, nil)
	if err != nil {
		t.Fatalf("planOrganize 出错: %v", err)
	}
	m := planMap(plan.Items)
	it, ok := m[p]
	if !ok {
		t.Fatalf("空前缀时子目录文件应正常计入: %s", p)
	}
	if it.To != filepath.Join(root, "202605", "note.txt") || it.Source != "dirname" {
		t.Errorf("空前缀计划项 = (%s, %s), want (%s, dirname)", it.To, it.Source, filepath.Join(root, "202605", "note.txt"))
	}
	if plan.Counts.Planned != 1 {
		t.Errorf("counts = %+v, want Planned=1", plan.Counts)
	}
}

// TestPlanOrganizeMtime1970 挂账用例：mtime 被拨到 1970 时 Mtime 信号被年份护栏（saneDate 下限 1980）拦下，
// 仅勾 Mtime 的信号链全落空 → 文件落「待归类」并计 Pending，而不是拿 1970 当归档日期。
func TestPlanOrganizeMtime1970(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	now := time.Now()
	p := writeAgedFile(t, filepath.Join(root, "old.txt"), []byte("mtime 是 1970"), time.Hour)
	stale := time.Date(1970, 1, 2, 3, 4, 5, 0, time.Local)
	if err := os.Chtimes(p, stale, stale); err != nil {
		t.Fatalf("拨回 1970 失败: %v", err)
	}
	plan, err := planOrganize(organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Mtime: true}}, now, nil)
	if err != nil {
		t.Fatalf("planOrganize 出错: %v", err)
	}
	items := plan.Items
	if len(items) != 1 || items[0].From != p || items[0].To != filepath.Join(root, "KK待归类", "old.txt") || items[0].Source != "pending" {
		t.Errorf("1970 mtime 计划项 = %+v, want from=%s to=%s source=pending", items, p, filepath.Join(root, "KK待归类", "old.txt"))
	}
	if plan.Counts.Pending != 1 || plan.Counts.Planned != 0 {
		t.Errorf("counts = %+v, want Pending=1 Planned=0", plan.Counts)
	}
	// R1 明细：Pending 明细行 To 留空
	if len(plan.Pending) != 1 || plan.Pending[0].From != p || plan.Pending[0].To != "" || plan.Pending[0].Source != "pending" {
		t.Errorf("Pending 明细 = %+v, want From=%s To=空 Source=pending", plan.Pending, p)
	}
}

// TestMoveFileSafeSameVol 同卷移动（默认 rename 路径）：源消失、目标存在且字节一致。
func TestMoveFileSafeSameVol(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	src := writeAgedFile(t, filepath.Join(root, "src", "a.txt"), []byte("同卷内容"), time.Hour)
	dst := filepath.Join(root, "dst", "a.txt")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("创建目标目录失败: %v", err)
	}
	if err := moveFileSafe(src, dst); err != nil {
		t.Fatalf("moveFileSafe 出错: %v", err)
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Errorf("移动后源应消失: %s (err=%v)", src, err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "同卷内容" {
		t.Errorf("目标内容 = %q err=%v, want %q", got, err, "同卷内容")
	}
}

// TestMoveFileSafeForceCopy 跨卷模拟（forceCopy=true 强制走 copy 路径）：源消失、目标字节一致、
// 目标目录不残留 .kkpart 临时件；非 Windows 平台另验证权限随源保留。
func TestMoveFileSafeForceCopy(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	src := writeAgedFile(t, filepath.Join(root, "vol1", "a.txt"), []byte("跨卷内容-模拟"), time.Hour)
	dst := filepath.Join(root, "vol2", "a.txt")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("创建目标目录失败: %v", err)
	}
	if runtime.GOOS != "windows" { // Windows 无 POSIX 权限位，只在类 Unix 断言
		if err := os.Chmod(src, 0o640); err != nil {
			t.Fatalf("设置源权限失败: %v", err)
		}
	}
	if err := moveFileSafeEx(src, dst, true); err != nil {
		t.Fatalf("moveFileSafeEx 出错: %v", err)
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Errorf("移动后源应消失: %s (err=%v)", src, err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "跨卷内容-模拟" {
		t.Errorf("目标内容 = %q err=%v, want %q", got, err, "跨卷内容-模拟")
	}
	if _, err := os.Lstat(dst + ".kkpart"); !os.IsNotExist(err) {
		t.Errorf("成功后不应残留 .kkpart 临时件: %s (err=%v)", dst+".kkpart", err)
	}
	if runtime.GOOS != "windows" {
		st, serr := os.Stat(dst)
		if serr != nil || st.Mode().Perm() != 0o640 {
			t.Errorf("目标权限 = %v err=%v, want 0640（应随源保留）", st.Mode().Perm(), serr)
		}
	}
}

// TestMoveFileSafeNoReplaceEEXIST 零覆盖竞态防护（Critical 审查）：uniqueDest 探测通过后、实际移动前
// 目标名被外部进程抢占（renameNoReplace 返回 EEXIST）——rename 分支与 copy 转正分支都必须整项失败、
// 源文件与外部目标内容均原样保留，绝不覆盖。stub 注入点模拟抢占，Windows 开发态同样可测调用方逻辑。
func TestMoveFileSafeNoReplaceEEXIST(t *testing.T) {
	orig := renameNoReplace
	renameNoReplace = func(src, dst string) error { return fs.ErrExist }
	t.Cleanup(func() { renameNoReplace = orig })

	root := filepath.Clean(t.TempDir())
	// rename 分支：同卷移动被抢占
	src1 := writeAgedFile(t, filepath.Join(root, "a", "f1.txt"), []byte("同卷源"), time.Hour)
	dst1 := filepath.Join(root, "b", "f1.txt")
	if err := os.MkdirAll(filepath.Dir(dst1), 0o755); err != nil {
		t.Fatalf("创建目标目录失败: %v", err)
	}
	err := moveFileSafe(src1, dst1)
	if err == nil || !strings.Contains(err.Error(), "已被外部占用") {
		t.Fatalf("rename 分支被抢占应整项失败, got err=%v", err)
	}
	if _, serr := os.Lstat(src1); serr != nil {
		t.Errorf("被拒后源应原样保留: %v", serr)
	}
	// copy 分支（跨卷模拟）：临时件转正时被抢占，临时件须清理、源保留
	src2 := writeAgedFile(t, filepath.Join(root, "c", "f2.txt"), []byte("跨卷源"), time.Hour)
	dst2 := filepath.Join(root, "d", "f2.txt")
	if err := os.MkdirAll(filepath.Dir(dst2), 0o755); err != nil {
		t.Fatalf("创建目标目录失败: %v", err)
	}
	if err := moveFileSafeEx(src2, dst2, true); err == nil {
		t.Fatalf("copy 转正被抢占应整项失败")
	}
	if _, serr := os.Lstat(src2); serr != nil {
		t.Errorf("copy 被拒后源应原样保留: %v", serr)
	}
	if _, serr := os.Lstat(dst2 + ".kkpart"); !os.IsNotExist(serr) {
		t.Errorf("被拒后不应残留 .kkpart 临时件: %v", serr)
	}
}

// TestMoveFileSafeInterruptedKKPart 跨卷中断闭环（残件覆盖）：上次 copy 中断在目标目录留下写了一半的
// .kkpart 残件，重跑同一次移动应直接截断覆盖残件并正常完成，残件不被误当正式文件。
func TestMoveFileSafeInterruptedKKPart(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	src := writeAgedFile(t, filepath.Join(root, "vol1", "b.txt"), []byte("完整内容应当胜出"), time.Hour)
	dst := filepath.Join(root, "vol2", "b.txt")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("创建目标目录失败: %v", err)
	}
	if err := os.WriteFile(dst+".kkpart", []byte("写了一半的残"), 0o644); err != nil { // 模拟上次中断残件
		t.Fatalf("预置 .kkpart 残件失败: %v", err)
	}
	if err := moveFileSafeEx(src, dst, true); err != nil {
		t.Fatalf("moveFileSafeEx 出错: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "完整内容应当胜出" {
		t.Errorf("目标内容 = %q err=%v, want %q（残件必须被覆盖而非拼接）", got, err, "完整内容应当胜出")
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Errorf("移动后源应消失: %s (err=%v)", src, err)
	}
	if _, err := os.Lstat(dst + ".kkpart"); !os.IsNotExist(err) {
		t.Errorf("完成后不应残留 .kkpart: %s (err=%v)", dst+".kkpart", err)
	}
}

// TestUniqueDest 目标名占用时生成 "stem (N).ext"：空闲时原样返回；一次占用取 (2)；连环占用取 (3)。
func TestUniqueDest(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	free := filepath.Join(root, "photo.jpg")
	if got := uniqueDest(free); got != free {
		t.Errorf("名字空闲时 uniqueDest = %q, want 原样 %q", got, free)
	}
	taken := filepath.Join(root, "IMG_20260520.jpg")
	if err := os.WriteFile(taken, []byte("x"), 0o644); err != nil {
		t.Fatalf("预置占用文件失败: %v", err)
	}
	if got := uniqueDest(taken); got != filepath.Join(root, "IMG_20260520 (2).jpg") {
		t.Errorf("一次占用时 uniqueDest = %q, want %q", got, filepath.Join(root, "IMG_20260520 (2).jpg"))
	}
	if err := os.WriteFile(filepath.Join(root, "IMG_20260520 (2).jpg"), []byte("x"), 0o644); err != nil { // 连环占用
		t.Fatalf("预置第二个占用文件失败: %v", err)
	}
	if got := uniqueDest(taken); got != filepath.Join(root, "IMG_20260520 (3).jpg") {
		t.Errorf("连环占用时 uniqueDest = %q, want %q", got, filepath.Join(root, "IMG_20260520 (3).jpg"))
	}
}

// TestResolveStaleCopy 跨卷中断闭环（同内容删源）：src 与 dst 同内容 → 删源返回 true；
// 内容不同 → 不删返回 false；src 已不存在（无需闭环）→ (false, nil)。
func TestResolveStaleCopy(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	// 同内容：模拟「rename 完成、删源前崩溃」的残局
	src1 := writeAgedFile(t, filepath.Join(root, "s1.txt"), []byte("同一份内容"), time.Hour)
	dst1 := filepath.Join(root, "d1.txt")
	if err := os.WriteFile(dst1, []byte("同一份内容"), 0o644); err != nil {
		t.Fatalf("预置目标失败: %v", err)
	}
	done, err := resolveStaleCopy(src1, dst1)
	if err != nil || !done {
		t.Errorf("同内容应删源返回 true: done=%v err=%v", done, err)
	}
	if _, lerr := os.Lstat(src1); !os.IsNotExist(lerr) {
		t.Errorf("同内容闭环后源应被删除: %s (err=%v)", src1, lerr)
	}
	if _, lerr := os.Lstat(dst1); lerr != nil {
		t.Errorf("闭环不得动目标: %s (err=%v)", dst1, lerr)
	}
	// 异内容：闭环条件不满足，源必须原封不动
	src2 := writeAgedFile(t, filepath.Join(root, "s2.txt"), []byte("源内容"), time.Hour)
	dst2 := filepath.Join(root, "d2.txt")
	if err := os.WriteFile(dst2, []byte("目标内容不一样"), 0o644); err != nil {
		t.Fatalf("预置目标失败: %v", err)
	}
	done, err = resolveStaleCopy(src2, dst2)
	if err != nil || done {
		t.Errorf("异内容不应删源: done=%v err=%v", done, err)
	}
	if _, lerr := os.Lstat(src2); lerr != nil {
		t.Errorf("异内容时源必须保留: %s (err=%v)", src2, lerr)
	}
	// src 已不存在：无需闭环，静默返回
	done, err = resolveStaleCopy(filepath.Join(root, "ghost.txt"), dst2)
	if err != nil || done {
		t.Errorf("src 不存在时应返回 (false, nil): done=%v err=%v", done, err)
	}
}

// TestPlanOrganizePending 验证兜底：全部信号落空且 Mtime 未勾选 → 归入「待归类」，Pending 计数。
func TestPlanOrganizePending(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	now := time.Now()
	p := writeAgedFile(t, filepath.Join(root, "note.txt"), []byte("无信号且 mtime 关闭"), time.Hour)
	plan, err := planOrganize(organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true, Video: true, Filename: true, Dirname: true, Mtime: false}}, now, nil)
	if err != nil {
		t.Fatalf("planOrganize 出错: %v", err)
	}
	items := plan.Items
	if len(items) != 1 || items[0].From != p || items[0].To != filepath.Join(root, "KK待归类", "note.txt") || items[0].Source != "pending" {
		t.Errorf("待归类计划项 = %+v, want from=%s to=%s source=pending", items, p, filepath.Join(root, "KK待归类", "note.txt"))
	}
	if plan.Counts.Pending != 1 || plan.Counts.Planned != 0 || plan.Counts.Duplicates != 0 {
		t.Errorf("counts = %+v, want Pending=1 Planned=0 Duplicates=0", plan.Counts)
	}
}

// ---------- Task 7 端点集成测试（preview/execute 后台任务 + status 轮询 + cancel + 批次/报告落盘） ----------

// startOrganizeTestServer 起测试服务：TOOLBOX_ALLOW_NO_ACL=1 跳过 ACL，pkgVar 指向临时目录（测完还原）。
func startOrganizeTestServer(t *testing.T) *server {
	t.Helper()
	t.Setenv(allowNoACLEnvKey, "1")
	oldPkgVar := pkgVar
	pkgVar = t.TempDir()
	t.Cleanup(func() { pkgVar = oldPkgVar })
	return newServer()
}

// organizeReq 发 JSON 请求（带测试用户身份 uid=1000）并解析响应为 map。
func organizeReq(t *testing.T, s *server, method, path string, body any) (*http.Response, map[string]any) {
	t.Helper()
	return organizeReqAs(t, s, method, path, body, "1000")
}

// organizeReqAs 以指定 uid 发 JSON 请求（归属隔离测试模拟多用户），其余行为同 organizeReq。
func organizeReqAs(t *testing.T, s *server, method, path string, body any, uid string) (*http.Response, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Trim-Userid", uid)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		out = nil
	}
	return rec.Result(), out
}

// TestOrganizeOwnershipIsolation 归属隔离（Critical [95]）：execute/undo/status/cancel/batches 按
// 发起用户 uid 隔离——用户 B 看不到 A 的批次、还原不了 A 的批次（含 uid=0 的旧版报告）、
// 取消不了 A 的运行中任务、status 拿不到 A 的报告详情（防文件路径泄露）；A 自己全链路不受影响。
func TestOrganizeOwnershipIsolation(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	writeAgedFile(t, filepath.Join(root, "IMG_1.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "IMG_2.jpg"), BuildJPEGWithEXIF("2026:05:21 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}

	// 用户 A（1000）执行归档
	respA, outA := organizeReqAs(t, s, http.MethodPost, "/api/organize/execute", opts, "1000")
	if respA.StatusCode != http.StatusAccepted {
		t.Fatalf("A execute 状态码 = %d, want 202", respA.StatusCode)
	}
	opID, _ := outA["operation_id"].(string)
	if st := pollOrganizeStatus(t, s, "done"); jsonInt(jsonMap(st["report"])["moved"]) != 2 {
		t.Fatalf("A 报告 moved = %v, want 2", st["report"])
	}

	// 用户 B（2000）status：不泄露 A 的报告/预览/undo 详情
	respB, stB := organizeReqAs(t, s, http.MethodGet, "/api/organize/status", nil, "2000")
	if respB.StatusCode != http.StatusOK || stB["report"] != nil || stB["preview"] != nil || stB["undo"] != nil {
		t.Errorf("B status = %d %v, want 200 且 report/preview/undo 均为 null", respB.StatusCode, stB)
	}

	// 用户 B batches：看不到 A 的批次；A 自己能看到
	if n := len(jsonSlice(mustBatches(t, s, "2000")["batches"])); n != 0 {
		t.Errorf("B batches 条数 = %d, want 0", n)
	}
	if n := len(jsonSlice(mustBatches(t, s, "1000")["batches"])); n != 1 {
		t.Errorf("A batches 条数 = %d, want 1", n)
	}

	// 用户 B undo A 的批次：403
	respB, _ = organizeReqAs(t, s, http.MethodPost, "/api/organize/undo/"+opID, nil, "2000")
	if respB.StatusCode != http.StatusForbidden {
		t.Errorf("B undo A 批次状态码 = %d, want 403", respB.StatusCode)
	}

	// 旧版报告（uid=0）对 B 同样拒绝还原
	oldOp := newOperationID()
	if err := os.MkdirAll(filepath.Dir(organizeHistoryPath(oldOp)), 0o755); err != nil {
		t.Fatalf("建 history 目录失败: %v", err)
	}
	if err := os.WriteFile(organizeHistoryPath(oldOp), []byte(filepath.Join(root, "x.txt")+organizeSep+filepath.Join(root, "y.txt")+"\n"), 0o644); err != nil {
		t.Fatalf("写旧版批次失败: %v", err)
	}
	if err := os.WriteFile(organizeReportPath(oldOp), []byte(`{"moved":1}`), 0o644); err != nil {
		t.Fatalf("写旧版报告失败: %v", err)
	}
	respB, _ = organizeReqAs(t, s, http.MethodPost, "/api/organize/undo/"+oldOp, nil, "2000")
	if respB.StatusCode != http.StatusForbidden {
		t.Errorf("B undo 旧版批次状态码 = %d, want 403", respB.StatusCode)
	}

	// 用户 A undo 自己的批次：202 且可完成还原
	respA, _ = organizeReqAs(t, s, http.MethodPost, "/api/organize/undo/"+opID, nil, "1000")
	if respA.StatusCode != http.StatusAccepted {
		t.Fatalf("A undo 自己批次状态码 = %d, want 202", respA.StatusCode)
	}
	if st := pollOrganizeStatus(t, s, "done"); jsonInt(jsonMap(st["undo"])["restored"]) != 2 {
		t.Fatalf("A undo 结果 = %v, want restored=2", st["undo"])
	}

	// running 归属隔离（cancel）：手工构造 A 的运行态与取消函数，B 取消 403 且不触发，A 取消成功
	var cancelled bool
	s.organizeMu.Lock()
	s.organizeCancel = func() { cancelled = true }
	s.organizeProg = organizeProgress{Running: true, Phase: "moving", UID: 1000}
	s.organizeMu.Unlock()
	respB, _ = organizeReqAs(t, s, http.MethodPost, "/api/organize/cancel", nil, "2000")
	if respB.StatusCode != http.StatusForbidden {
		t.Errorf("B cancel A 任务状态码 = %d, want 403", respB.StatusCode)
	}
	if cancelled {
		t.Errorf("B 的 cancel 不得触发 A 任务的取消函数")
	}
	respA, outC := organizeReqAs(t, s, http.MethodPost, "/api/organize/cancel", nil, "1000")
	if respA.StatusCode != http.StatusOK || outC["cancelled"] != true || !cancelled {
		t.Errorf("A cancel 自己任务 = %d %v cancelled=%v, want 200 true", respA.StatusCode, outC, cancelled)
	}
}

// mustBatches 取批次列表响应，失败时 Fatal。
func mustBatches(t *testing.T, s *server, uid string) map[string]any {
	t.Helper()
	resp, out := organizeReqAs(t, s, http.MethodGet, "/api/organize/batches", nil, uid)
	if resp.StatusCode != http.StatusOK || out == nil {
		t.Fatalf("batches(uid=%s) 状态码 = %d out=%v, want 200", uid, resp.StatusCode, out)
	}
	return out
}

// pollOrganizeStatus 轮询 status 至目标 phase 且非 running（5 秒上限、10ms 间隔），避免死等。
func pollOrganizeStatus(t *testing.T, s *server, wantPhase string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, st := organizeReq(t, s, http.MethodGet, "/api/organize/status", nil)
		if resp.StatusCode == http.StatusOK && st != nil && st["phase"] == wantPhase && st["running"] == false {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("轮询 status 超时，未达到 phase=%s", wantPhase)
	return nil
}

// jsonMap / jsonSlice / jsonInt 从解码后的 any 取嵌套结构。
func jsonMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func jsonSlice(v any) []any {
	l, _ := v.([]any)
	return l
}

func jsonInt(v any) int {
	f, _ := v.(float64)
	return int(f)
}

// TestOrganizePreviewEndpoint preview 后台任务：202 立即返回、轮询 preview_done 拿聚合结果
// （groups 计数、sample≤5、待定/重复明细全列），preview 不移动任何文件。
func TestOrganizePreviewEndpoint(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	pA := writeAgedFile(t, filepath.Join(root, "a1.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "a2.jpg"), BuildJPEGWithEXIF("2026:05:21 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "a3.jpg"), BuildJPEGWithEXIF("2026:05:22 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "pend.jpg"), []byte{0xFF, 0xD8, 0xFF, 0xD9}, time.Hour) // 无 EXIF 的最小 JPEG → 待定
	writeAgedFile(t, filepath.Join(root, "KK202605", "dup.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	pDup := writeAgedFile(t, filepath.Join(root, "dup.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	// root 一级日期命名的已有目录（去前缀后的归档产物）→ 已归档区整棵跳过；深层日期目录不受影响照常归档
	writeAgedFile(t, filepath.Join(root, "202605", "done.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "trip", "20260520", "deep.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)

	// 根不存在 404（R3 端点层兜底）
	badRoot := filepath.Join(root, "nope")
	resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/preview", organizeOptions{Root: badRoot, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("根不存在的 preview 状态码 = %d, want 404", resp.StatusCode)
	}

	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	resp, _ = organizeReq(t, s, http.MethodPost, "/api/organize/preview", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("preview 状态码 = %d, want 202", resp.StatusCode)
	}
	st := pollOrganizeStatus(t, s, "preview_done")
	pv := jsonMap(st["preview"])
	if pv == nil {
		t.Fatalf("preview_done 缺少 preview 字段: %v", st)
	}
	counts := jsonMap(pv["counts"])
	if jsonInt(counts["planned"]) != 4 || jsonInt(counts["pending"]) != 1 || jsonInt(counts["duplicates"]) != 1 || jsonInt(counts["archived"]) != 1 {
		t.Errorf("preview counts = %v, want planned=4 pending=1 duplicates=1 archived=1", counts)
	}
	groups := jsonSlice(pv["groups"])
	if len(groups) != 2 {
		t.Errorf("groups 数 = %d, want 2（KK202605 与 KK待归类）", len(groups))
	}
	for _, g := range groups {
		gm := jsonMap(g)
		if len(jsonSlice(gm["sample"])) > 5 {
			t.Errorf("sample 超过 5 条: %v", gm)
		}
		switch gm["dir"] {
		case "KK202605":
			if jsonInt(gm["count"]) != 4 {
				t.Errorf("KK202605 组计数 = %v, want 4", gm["count"])
			}
			// exif 抽样项带 meta 备注：BuildJPEGWithEXIF 无机型标签 → 只有拍摄时刻 "HH:MM"
			for _, sm := range jsonSlice(gm["sample"]) {
				if got := jsonMap(sm)["meta"]; got != "10:00" {
					t.Errorf("抽样项 meta = %v, want \"10:00\"（无机型时仅展示时刻）", got)
				}
			}
		case "KK待归类":
			if jsonInt(gm["count"]) != 1 {
				t.Errorf("KK待归类 组计数 = %v, want 1", gm["count"])
			}
		default:
			t.Errorf("意外的分组目录: %v", gm["dir"])
		}
	}
	if pend := jsonSlice(pv["pending"]); len(pend) != 1 || jsonMap(pend[0])["from"] != filepath.Join(root, "pend.jpg") {
		t.Errorf("待定明细 = %v, want 仅 %s", pend, filepath.Join(root, "pend.jpg"))
	}
	if dups := jsonSlice(pv["duplicates"]); len(dups) != 1 || jsonMap(dups[0])["from"] != pDup {
		t.Errorf("重复明细 = %v, want 仅 %s", dups, pDup)
	}
	// preview 只读：任何源文件都不得被移动
	for _, p := range []string{pA, pDup, filepath.Join(root, "pend.jpg")} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("preview 不得移动文件: %s (err=%v)", p, err)
		}
	}
}

// TestOrganizeExecuteEndpoint execute 全链路：启动校验（根 404/空前缀 400/带分隔符前缀 400）、202 返回 operation_id、
// 轮询 done 后文件已移动、批次文件行数与 \x1f 分隔符、报告落盘、幂等重扫（第二轮待移动 0 项）、
// 同前缀重跑 400 冲突、强退重进（全新 server）status 回放最近报告。
func TestOrganizeExecuteEndpoint(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	files := []string{
		writeAgedFile(t, filepath.Join(root, "a1.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "a2.jpg"), BuildJPEGWithEXIF("2026:05:21 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "b.jpg"), BuildJPEGWithEXIF("2026:06:01 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "pend.jpg"), []byte{0xFF, 0xD8, 0xFF, 0xD9}, time.Hour),
	}
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}

	// 启动校验：根不存在 404；空前缀/含路径分隔符/含 \x1f 的前缀均 400
	badRoot := opts
	badRoot.Root = filepath.Join(root, "nope")
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/execute", badRoot); resp.StatusCode != http.StatusNotFound {
		t.Errorf("根不存在的 execute 状态码 = %d, want 404", resp.StatusCode)
	}
	for _, badPrefix := range []string{"", "a/b", "a\\b", "a\x1fb"} {
		o := opts
		o.Prefix = badPrefix
		resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", o)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("非法前缀 %q 状态码 = %d, want 400 (%v)", badPrefix, resp.StatusCode, m)
		}
	}

	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID, _ := m["operation_id"].(string)
	if opID == "" {
		t.Fatalf("execute 未返回 operation_id: %v", m)
	}

	st := pollOrganizeStatus(t, s, "done")
	rep := jsonMap(st["report"])
	if rep == nil {
		t.Fatalf("done 缺少 report: %v", st)
	}
	if jsonInt(rep["moved"]) != 4 || jsonInt(rep["pending"]) != 1 || jsonInt(rep["failed"]) != 0 || jsonInt(rep["dup_skipped"]) != 0 {
		t.Errorf("report = %v, want moved=4 pending=1 failed=0 dup_skipped=0", rep)
	}
	// 源全部移走、目标就位
	for _, f := range files {
		if _, err := os.Lstat(f); !os.IsNotExist(err) {
			t.Errorf("源应已移走: %s (err=%v)", f, err)
		}
	}
	for _, dst := range []string{
		filepath.Join(root, "KK202605", "a1.jpg"),
		filepath.Join(root, "KK202605", "a2.jpg"),
		filepath.Join(root, "KK202606", "b.jpg"),
		filepath.Join(root, "KK待归类", "pend.jpg"),
	} {
		if _, err := os.Lstat(dst); err != nil {
			t.Errorf("目标应存在: %s (err=%v)", dst, err)
		}
	}
	// 批次文件：行数=移动数、每行含 \x1f 分隔符
	hist, err := os.ReadFile(filepath.Join(pkgVar, "organize", "history", opID+".txt"))
	if err != nil {
		t.Fatalf("批次文件不存在: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(hist), "\n"), "\n")
	if len(lines) != 4 {
		t.Errorf("批次文件行数 = %d, want 4（内容=%q）", len(lines), string(hist))
	}
	for _, ln := range lines {
		if !strings.Contains(ln, "\x1f") {
			t.Errorf("批次行缺少 \\x1f 分隔符: %q", ln)
		}
	}
	// 报告落盘且可解析
	repRaw, err := os.ReadFile(filepath.Join(pkgVar, "organize", "reports", opID+".json"))
	if err != nil {
		t.Fatalf("报告文件不存在: %v", err)
	}
	var repOnDisk organizeReport
	if err := json.Unmarshal(repRaw, &repOnDisk); err != nil {
		t.Fatalf("报告 JSON 解析失败: %v", err)
	}
	if repOnDisk.Moved != 4 || repOnDisk.Failed != 0 {
		t.Errorf("落盘报告 = %+v, want Moved=4 Failed=0", repOnDisk)
	}
	// 幂等重扫：同参数再 plan，前缀目录整棵排除，待移动 0 项
	plan, err := planOrganize(opts, time.Now(), nil)
	if err != nil {
		t.Fatalf("第二轮 planOrganize 出错: %v", err)
	}
	if len(plan.Items) != 0 {
		t.Errorf("第二轮计划应无待移动项, got %d: %+v", len(plan.Items), plan.Items)
	}
	// 同前缀重跑：一级已存在 KK 开头目录 → 400 冲突提示
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(fmt.Sprint(m["error"]), "前缀与前次整理冲突") {
		t.Errorf("同前缀重跑应 400 冲突: code=%d resp=%v", resp.StatusCode, m)
	}
	// 强退重进：全新 server（进程内状态为空）读最近一次落盘报告
	s2 := newServer()
	resp2, st2 := organizeReq(t, s2, http.MethodGet, "/api/organize/status", nil)
	if resp2.StatusCode != http.StatusOK || st2 == nil || st2["running"] != false || st2["phase"] != "done" {
		t.Errorf("强退重进 status = %d %v, want 200 idle done", resp2.StatusCode, st2)
	} else if rep2 := jsonMap(st2["report"]); rep2 == nil || jsonInt(rep2["moved"]) != 4 {
		t.Errorf("强退重进应回放最近报告: %v", st2)
	}
}

// TestOrganizeExecuteCancelAndMutex running 互斥（二次 execute/preview 409）与 cancel 中断：
// 被取消后已完成项保留、failed_list 记一条汇总行、剩余项原地未动。
func TestOrganizeExecuteCancelAndMutex(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	const n = 400
	for i := 0; i < n; i++ {
		writeAgedFile(t, filepath.Join(root, fmt.Sprintf("f%03d.jpg", i)), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	}
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	// running 期间：二次 execute/preview 均 409
	if resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts); resp.StatusCode != http.StatusConflict || !strings.Contains(fmt.Sprint(m["error"]), "正在归类中") {
		t.Errorf("running 期间二次 execute 应 409: code=%d resp=%v", resp.StatusCode, m)
	}
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/preview", opts); resp.StatusCode != http.StatusConflict {
		t.Errorf("running 期间 preview 应 409, got %d", resp.StatusCode)
	}
	// cancel 中断
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/cancel", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel 状态码 = %d, want 200 (%v)", resp.StatusCode, m)
	}
	st := pollOrganizeStatus(t, s, "done")
	rep := jsonMap(st["report"])
	if rep == nil {
		t.Fatalf("cancel 后 done 缺少 report: %v", st)
	}
	moved := jsonInt(rep["moved"])
	if moved >= n {
		t.Fatalf("cancel 后不应全部完成: moved=%d", moved)
	}
	found := false
	for _, ln := range jsonSlice(rep["failed_list"]) {
		if txt, ok := ln.(string); ok && strings.Contains(txt, "被用户取消") {
			found = true
		}
	}
	if !found {
		t.Errorf("failed_list 应含「被用户取消」汇总行: %v", rep["failed_list"])
	}
	// 取消不属于失败：报告独立标记 cancelled，failed 保持 0（审查 4：避免「失败 0」与明细自相矛盾）
	if rep["cancelled"] != true {
		t.Errorf("取消后报告应带 cancelled=true: %v", rep["cancelled"])
	}
	if jsonInt(rep["failed"]) != 0 {
		t.Errorf("取消不应计入 failed = %v, want 0", rep["failed"])
	}
	// 剩余项原地未动
	remaining := 0
	for i := 0; i < n; i++ {
		if _, err := os.Lstat(filepath.Join(root, fmt.Sprintf("f%03d.jpg", i))); err == nil {
			remaining++
		}
	}
	if remaining != n-moved {
		t.Errorf("原位残留文件数 = %d, want %d（= 总数-已移动）", remaining, n-moved)
	}
}

// ---------- Task 8 端点集成测试（batches 列表 + undo 逐对容错还原） ----------

// TestOrganizeUndoSkippedPairsAndKeptBatch execute 造批次 → 外部干扰（删原子目录/预占原路径/移走新路径文件）→
// undo 倒序还原：可还原对回原位（子目录被删后由 MkdirAll 重建）、预占对跳过且外部文件原样 KK 侧未动、
// 新路径消失对计跳过；有跳过时批次文件保留剩余行（R2 线索不丢）、报告保留。
func TestOrganizeUndoSkippedPairsAndKeptBatch(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	pA1 := writeAgedFile(t, filepath.Join(root, "a1.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	pNested := writeAgedFile(t, filepath.Join(root, "album", "20260512备份", "nested.txt"), []byte("子目录内容"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "a3.jpg"), BuildJPEGWithEXIF("2026:05:21 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true, Dirname: true}}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID, _ := m["operation_id"].(string)
	st := pollOrganizeStatus(t, s, "done")
	if jsonInt(jsonMap(st["report"])["moved"]) != 3 {
		t.Fatalf("execute report = %v, want moved=3", st["report"])
	}
	// batches 列表：单批次摘要（行数=3、报告可读）
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("batches 状态码 = %d, want 200", resp.StatusCode)
	}
	bs := jsonSlice(m["batches"])
	if len(bs) != 1 {
		t.Fatalf("batches 数 = %d, want 1 (%v)", len(bs), m)
	}
	entry := jsonMap(bs[0])
	if entry["operation_id"] != opID || jsonInt(entry["lines"]) != 3 || jsonInt(entry["bad_lines"]) != 0 {
		t.Errorf("批次摘要 = %v, want op=%s lines=3 bad_lines=0", entry, opID)
	}
	if rep := jsonMap(entry["report"]); rep == nil || jsonInt(rep["moved"]) != 3 {
		t.Errorf("批次报告摘要 = %v, want moved=3", entry["report"])
	}
	// 外部干扰：删原子目录（undo 需 MkdirAll 重建）、预占 a1 原路径、移走 a3 的新路径文件
	if err := os.RemoveAll(filepath.Join(root, "20260512备份")); err != nil {
		t.Fatalf("删除原子目录失败: %v", err)
	}
	if err := os.WriteFile(pA1, []byte("外部新文件"), 0o644); err != nil {
		t.Fatalf("预占原路径失败: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "KK202605", "a3.jpg")); err != nil {
		t.Fatalf("移走新路径文件失败: %v", err)
	}
	// undo：202 立即返回 → 轮询 done 取 undo 结果
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/undo/"+opID, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("undo 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	st = pollOrganizeStatus(t, s, "done")
	un := jsonMap(st["undo"])
	if un == nil {
		t.Fatalf("undo done 缺少 undo 字段: %v", st)
	}
	if jsonInt(un["restored"]) != 1 || jsonInt(un["skipped_src_taken"]) != 1 || jsonInt(un["skipped_new_missing"]) != 1 || jsonInt(un["failed"]) != 0 {
		t.Errorf("undo 结果 = %v, want restored=1 skipped_src_taken=1 skipped_new_missing=1 failed=0", un)
	}
	if un["batch_kept"] != true || len(jsonSlice(un["detail"])) != 2 {
		t.Errorf("undo 保留态 = %v, want batch_kept=true 且 detail 2 条", un)
	}
	// 可还原对回原位：子目录已删仍由 MkdirAll 重建
	got, err := os.ReadFile(pNested)
	if err != nil || string(got) != "子目录内容" {
		t.Errorf("nested.txt 还原 = %q err=%v, want 子目录内容（子目录应重建）", got, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "KK202605", "nested.txt")); !os.IsNotExist(err) {
		t.Errorf("还原后新路径应消失 (err=%v)", err)
	}
	// 预占对：外部文件原样、KK 侧文件未动
	got, err = os.ReadFile(pA1)
	if err != nil || string(got) != "外部新文件" {
		t.Errorf("预占原路径的外部文件被改动: %q err=%v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "KK202605", "a1.jpg")); err != nil {
		t.Errorf("预占对的 KK 侧文件不得被移动: %v", err)
	}
	// R2：批次文件保留剩余行（仅预占对），报告保留；原子重写转正后无 .tmp 残留
	hist, err := os.ReadFile(filepath.Join(pkgVar, "organize", "history", opID+".txt"))
	if err != nil {
		t.Fatalf("有跳过时批次文件应保留: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(hist), "\n"), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "a1.jpg"+organizeSep) {
		t.Errorf("剩余批次行 = %q, want 仅 a1 预占对", string(hist))
	}
	if len(hist) == 0 {
		t.Errorf("保留的批次文件不应为 0 字节")
	}
	if _, err := os.Lstat(filepath.Join(pkgVar, "organize", "history", opID+".txt.tmp")); !os.IsNotExist(err) {
		t.Errorf("原子重写转正后不应残留 .tmp 临时件 (err=%v)", err)
	}
	if _, err := os.Lstat(filepath.Join(pkgVar, "organize", "reports", opID+".json")); err != nil {
		t.Errorf("有跳过时报告文件应保留: %v", err)
	}
}

// TestOrganizeUndoAllNewMissingDeletesBatch 全部对均为「新路径已消失」跳过时无可还原内容：
// 走删除分支（批次与报告删除、batches 清空），不留 0 字节批次文件挂在列表。
func TestOrganizeUndoAllNewMissingDeletesBatch(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID, _ := m["operation_id"].(string)
	pollOrganizeStatus(t, s, "done")
	if err := os.Remove(filepath.Join(root, "KK202605", "a.jpg")); err != nil { // 外部把新路径文件移走
		t.Fatalf("移走新路径文件失败: %v", err)
	}
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/undo/"+opID, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("undo 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	st := pollOrganizeStatus(t, s, "done")
	un := jsonMap(st["undo"])
	if un == nil || jsonInt(un["restored"]) != 0 || jsonInt(un["skipped_new_missing"]) != 1 || un["batch_kept"] != false {
		t.Fatalf("undo 结果 = %v, want restored=0 skipped_new_missing=1 batch_kept=false", un)
	}
	histPath := filepath.Join(pkgVar, "organize", "history", opID+".txt")
	if _, err := os.Lstat(histPath); !os.IsNotExist(err) {
		t.Errorf("无保留行时应删除批次文件而非留 0 字节残件 (err=%v)", err)
	}
	if _, err := os.Lstat(histPath + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("不应残留 .tmp 临时件 (err=%v)", err)
	}
	if _, err := os.Lstat(filepath.Join(pkgVar, "organize", "reports", opID+".json")); !os.IsNotExist(err) {
		t.Errorf("无保留行时报告文件应删除 (err=%v)", err)
	}
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK || len(jsonSlice(m["batches"])) != 0 {
		t.Errorf("批次清空后 batches 应为空: code=%d resp=%v", resp.StatusCode, m)
	}
}

// TestOrganizeUndoFullSuccessDeletesBatch 全成功 undo：文件全部回原位、批次文件与报告文件删除、batches 列表为空。
func TestOrganizeUndoFullSuccessDeletesBatch(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	pA := writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	pB := writeAgedFile(t, filepath.Join(root, "b.jpg"), BuildJPEGWithEXIF("2026:06:01 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID, _ := m["operation_id"].(string)
	pollOrganizeStatus(t, s, "done")
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/undo/"+opID, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("undo 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	st := pollOrganizeStatus(t, s, "done")
	un := jsonMap(st["undo"])
	if un == nil || jsonInt(un["restored"]) != 2 || jsonInt(un["failed"]) != 0 || jsonInt(un["skipped_src_taken"]) != 0 || jsonInt(un["skipped_new_missing"]) != 0 {
		t.Fatalf("undo 结果 = %v, want restored=2 且跳过/失败全零", un)
	}
	if un["batch_kept"] != false {
		t.Errorf("全成功时 batch_kept 应为 false: %v", un)
	}
	for _, p := range []string{pA, pB} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("还原后原路径应存在: %s (err=%v)", p, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "KK202605", "a.jpg")); !os.IsNotExist(err) {
		t.Errorf("还原后新路径应消失 (err=%v)", err)
	}
	if _, err := os.Lstat(filepath.Join(pkgVar, "organize", "history", opID+".txt")); !os.IsNotExist(err) {
		t.Errorf("全成功后批次文件应删除 (err=%v)", err)
	}
	if _, err := os.Lstat(filepath.Join(pkgVar, "organize", "reports", opID+".json")); !os.IsNotExist(err) {
		t.Errorf("全成功后报告文件应删除 (err=%v)", err)
	}
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK || len(jsonSlice(m["batches"])) != 0 {
		t.Errorf("全成功 undo 后 batches 应为空: code=%d resp=%v", resp.StatusCode, m)
	}
}

// TestOrganizeBatchDelete 删除历史批次端点：本人删除 200 且批次/报告文件消失、batches 列表同步为空；
// 他人 uid 删除 403（归属校验与 undo 同语义）；非法 opID 400、不存在批次 404。
func TestOrganizeBatchDelete(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: false, Signals: organizeSignals{Exif: true}}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID, _ := m["operation_id"].(string)
	pollOrganizeStatus(t, s, "done")
	if _, err := os.Lstat(organizeHistoryPath(opID)); err != nil {
		t.Fatalf("批次文件应已生成: %s (err=%v)", organizeHistoryPath(opID), err)
	}
	// 非法 opID：空/含路径分隔符 → 400
	if resp, _ := organizeReq(t, s, http.MethodDelete, "/api/organize/batches/", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("空 opID 状态码 = %d, want 400", resp.StatusCode)
	}
	if resp, _ := organizeReq(t, s, http.MethodDelete, "/api/organize/batches/a/b", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("含路径分隔符 opID 状态码 = %d, want 400", resp.StatusCode)
	}
	// 不存在的批次 → 404
	if resp, _ := organizeReq(t, s, http.MethodDelete, "/api/organize/batches/20260101-000000-abc", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("不存在批次状态码 = %d, want 404", resp.StatusCode)
	}
	// 他人 uid 删除 → 403（批次保留）
	if resp, _ := organizeReqAs(t, s, http.MethodDelete, "/api/organize/batches/"+opID, nil, "2000"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("他人删除状态码 = %d, want 403", resp.StatusCode)
	}
	if _, err := os.Lstat(organizeHistoryPath(opID)); err != nil {
		t.Errorf("被拒后批次文件应保留 (err=%v)", err)
	}
	// 本人删除 → 200，批次与报告文件消失、batches 为空
	resp, m = organizeReq(t, s, http.MethodDelete, "/api/organize/batches/"+opID, nil)
	if resp.StatusCode != http.StatusOK || m["deleted"] != true {
		t.Fatalf("本人删除 = code=%d resp=%v, want 200 deleted=true", resp.StatusCode, m)
	}
	if _, err := os.Lstat(organizeHistoryPath(opID)); !os.IsNotExist(err) {
		t.Errorf("删除后批次文件应消失 (err=%v)", err)
	}
	if _, err := os.Lstat(organizeReportPath(opID)); !os.IsNotExist(err) {
		t.Errorf("删除后报告文件应消失 (err=%v)", err)
	}
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK || len(jsonSlice(m["batches"])) != 0 {
		t.Errorf("删除后 batches 应为空: code=%d resp=%v", resp.StatusCode, m)
	}
	// 30 天保留期：再执行一批次（换前缀 MM 避开与首次整理的目录冲突）并把 mtime 回拨 31 天 → 列批次时自动清理
	writeAgedFile(t, filepath.Join(root, "b.jpg"), BuildJPEGWithEXIF("2026:06:01 10:00:00"), time.Hour)
	opts.Prefix = "MM"
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("第二次 execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID2, _ := m["operation_id"].(string)
	pollOrganizeStatus(t, s, "done")
	old := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(organizeHistoryPath(opID2), old, old); err != nil {
		t.Fatalf("回拨批次 mtime 失败: %v", err)
	}
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK || len(jsonSlice(m["batches"])) != 0 {
		t.Errorf("过期批次应被自动清理: code=%d resp=%v", resp.StatusCode, m)
	}
	if _, err := os.Lstat(organizeHistoryPath(opID2)); !os.IsNotExist(err) {
		t.Errorf("过期批次文件应被删除 (err=%v)", err)
	}
	if _, err := os.Lstat(organizeReportPath(opID2)); !os.IsNotExist(err) {
		t.Errorf("过期批次报告应被删除 (err=%v)", err)
	}
}

// TestOrganizeUndoValidationAndBatchesOrder undo 入参校验（空/带路径分隔符 opID 400、running 409、批次不存在 404）
// 与 batches 排序（mtime 倒序）、坏行计数 bad_lines、报告缺失时 report=null。
func TestOrganizeUndoValidationAndBatchesOrder(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	// 非法 opID：空 → 400；含路径分隔符 → 400（批次路径拼接防穿越）
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/undo/", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("空 opID 状态码 = %d, want 400", resp.StatusCode)
	}
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/undo/a/b", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("含路径分隔符 opID 状态码 = %d, want 400", resp.StatusCode)
	}
	// 不存在的批次 → 404
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/undo/20260101-000000-abc", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("不存在批次状态码 = %d, want 404", resp.StatusCode)
	}
	// running 期间 undo → 409「正在归类中」（直接构造内存 running 态，避免时序抖动）
	s.organizeMu.Lock()
	s.organizeProg.Running = true
	s.organizeMu.Unlock()
	if resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/undo/20260101-000000-abc", nil); resp.StatusCode != http.StatusConflict || !strings.Contains(fmt.Sprint(m["error"]), "正在归类中") {
		t.Errorf("running 期间 undo 应 409: code=%d resp=%v", resp.StatusCode, m)
	}
	s.organizeMu.Lock()
	s.organizeProg.Running = false
	s.organizeMu.Unlock()

	// 两个批次（先后两次 execute、不同前缀）；旧批次追加坏行并删其报告，回拨 mtime 保倒序可辨
	writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: false, Signals: organizeSignals{Exif: true}}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("第一次 execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opOld, _ := m["operation_id"].(string)
	pollOrganizeStatus(t, s, "done")
	writeAgedFile(t, filepath.Join(root, "b.jpg"), BuildJPEGWithEXIF("2026:06:01 10:00:00"), time.Hour)
	opts.Prefix = "MM"
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("第二次 execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opNew, _ := m["operation_id"].(string)
	pollOrganizeStatus(t, s, "done")
	histOld := filepath.Join(pkgVar, "organize", "history", opOld+".txt")
	f, err := os.OpenFile(histOld, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("追加坏行失败: %v", err)
	}
	if _, err := f.WriteString("外部编辑损坏的行\n"); err != nil {
		t.Fatalf("写入坏行失败: %v", err)
	}
	_ = f.Close()
	past := time.Now().Add(-2 * time.Hour) // 追加会刷新 mtime，回拨保证旧批次排在后面
	if err := os.Chtimes(histOld, past, past); err != nil {
		t.Fatalf("回拨旧批次 mtime 失败: %v", err)
	}
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("batches 状态码 = %d, want 200", resp.StatusCode)
	}
	bs := jsonSlice(m["batches"])
	if len(bs) != 2 {
		t.Fatalf("batches 数 = %d, want 2 (%v)", len(bs), m)
	}
	newEntry, oldEntry := jsonMap(bs[0]), jsonMap(bs[1])
	if newEntry["operation_id"] != opNew || oldEntry["operation_id"] != opOld {
		t.Errorf("batches 排序 = %v, want 新批次 %s 在前、旧批次 %s 在后", m, opNew, opOld)
	}
	if jsonInt(newEntry["lines"]) != 1 || jsonInt(newEntry["bad_lines"]) != 0 {
		t.Errorf("新批次摘要 = %v, want lines=1 bad_lines=0", newEntry)
	}
	if jsonInt(oldEntry["lines"]) != 1 || jsonInt(oldEntry["bad_lines"]) != 1 {
		t.Errorf("旧批次摘要 = %v, want lines=1 bad_lines=1（坏行不计入 lines）", oldEntry)
	}
	if rep := jsonMap(oldEntry["report"]); rep == nil || jsonInt(rep["moved"]) != 1 {
		t.Errorf("旧批次报告摘要 = %v, want moved=1", oldEntry["report"])
	}
	if rep := jsonMap(newEntry["report"]); rep == nil || jsonInt(rep["moved"]) != 1 {
		t.Errorf("新批次报告摘要 = %v, want moved=1", newEntry["report"])
	}
	// 归属隔离（Critical [95]）：删掉旧批次报告后归属不明，整条不再列出（无法被 undo，也不泄露存在性）
	if err := os.Remove(filepath.Join(pkgVar, "organize", "reports", opOld+".json")); err != nil {
		t.Fatalf("删除旧报告失败: %v", err)
	}
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	bs = jsonSlice(m["batches"])
	if len(bs) != 1 || jsonMap(bs[0])["operation_id"] != opNew {
		t.Errorf("删报告后 batches = %v, want 只剩新批次 %s", m, opNew)
	}
	// 报告缺失的批次 undo 同样拒绝（归属不明 403）
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/undo/"+opOld, nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("报告缺失批次 undo 状态码 = %d, want 403", resp.StatusCode)
	}
}

// TestOrganizeExecuteDuplicatesReport 重复清单链路：目标已存在同内容 → DupSkipped/DupList、源不动、报告落盘含重复清单。
// 场景里 KK202605 预先存在会被端点前缀冲突校验拦下（预期行为），故先验证 400 再直调执行 goroutine 覆盖报告内容。
func TestOrganizeExecuteDuplicatesReport(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	writeAgedFile(t, filepath.Join(root, "KK202605", "dup.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	pDup := writeAgedFile(t, filepath.Join(root, "dup.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	// 端点层：一级已存在 KK 开头目录 → 400
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("前缀冲突 execute 状态码 = %d, want 400", resp.StatusCode)
	}
	// 直调执行 goroutine：构造含重复清单的报告
	opID := newOperationID()
	s.runOrganizeExecute(opID, opts, 1000)
	st := pollOrganizeStatus(t, s, "done")
	rep := jsonMap(st["report"])
	if jsonInt(rep["dup_skipped"]) != 1 || len(jsonSlice(rep["dup_list"])) != 1 {
		t.Errorf("重复报告 = %v, want dup_skipped=1 且 dup_list 1 条", rep)
	}
	if jsonInt(rep["moved"]) != 0 || jsonInt(rep["failed"]) != 0 {
		t.Errorf("重复场景 report = %v, want moved=0 failed=0", rep)
	}
	if _, err := os.Lstat(pDup); err != nil {
		t.Errorf("内容重复的源不应被移动: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(pkgVar, "organize", "reports", opID+".json"))
	if err != nil {
		t.Fatalf("报告文件不存在: %v", err)
	}
	var repOnDisk organizeReport
	if err := json.Unmarshal(raw, &repOnDisk); err != nil {
		t.Fatalf("落盘报告 JSON 解析失败: %v", err)
	}
	if len(repOnDisk.DupList) != 1 || !strings.Contains(repOnDisk.DupList[0], pDup) {
		t.Errorf("落盘报告应含重复清单与源路径: %+v", repOnDisk)
	}
}

// TestOrganizeExecuteBatchInternalDup F1 批内同内容同名冲突：两个子目录各有一份逐字节相同的同名文件，
// plan 冲突预判只看得到 plan 之前已存在的目标（plan 时 KK 目标均不存在、双双进 items）；执行第二项时
// 必须按内容判重——第二份留原地（零删除铁律）、KK 目录只有 1 份无 (2) 序号副本、报告 dup_skipped=1
// 且 DupList 含该文件，而不是加序号留双份、也不是被残局闭环当残留删源。
func TestOrganizeExecuteBatchInternalDup(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	jpg := BuildJPEGWithEXIF("2026:05:20 10:00:00")
	pA := writeAgedFile(t, filepath.Join(root, "a", "IMG_1234.jpg"), jpg, time.Hour)
	pB := writeAgedFile(t, filepath.Join(root, "b", "IMG_1234.jpg"), append([]byte{}, jpg...), time.Hour) // 与 a 逐字节相同
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	opID := newOperationID()
	s.runOrganizeExecute(opID, opts, 1000)
	st := pollOrganizeStatus(t, s, "done")
	rep := jsonMap(st["report"])
	if jsonInt(rep["moved"]) != 1 || jsonInt(rep["dup_skipped"]) != 1 || jsonInt(rep["failed"]) != 0 {
		t.Fatalf("report = %v, want moved=1 dup_skipped=1 failed=0", rep)
	}
	dups := jsonSlice(rep["dup_list"])
	if len(dups) != 1 {
		t.Fatalf("dup_list 条数 = %d, want 1 (%v)", len(dups), rep["dup_list"])
	}
	if txt, _ := dups[0].(string); !strings.Contains(txt, pB) {
		t.Errorf("dup_list 应含第二份路径 %s: %v", pB, dups)
	}
	// KK 目录只有 1 份、无 (2) 序号副本
	if _, err := os.Lstat(filepath.Join(root, "KK202605", "IMG_1234.jpg")); err != nil {
		t.Errorf("KK 目标应存在且仅 1 份: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "KK202605", "IMG_1234 (2).jpg")); !os.IsNotExist(err) {
		t.Errorf("同内容冲突不得加序号留双份 (err=%v)", err)
	}
	// 源侧：第一份（字典序在前的 a/）已移走、第二份留原地
	if _, err := os.Lstat(pA); !os.IsNotExist(err) {
		t.Errorf("第一份应已移走: %s (err=%v)", pA, err)
	}
	if _, err := os.Lstat(pB); err != nil {
		t.Errorf("第二份应留原地: %s (err=%v)", pB, err)
	}
	// 落盘报告同样含重复清单
	raw, err := os.ReadFile(filepath.Join(pkgVar, "organize", "reports", opID+".json"))
	if err != nil {
		t.Fatalf("报告文件不存在: %v", err)
	}
	var repOnDisk organizeReport
	if err := json.Unmarshal(raw, &repOnDisk); err != nil {
		t.Fatalf("报告 JSON 解析失败: %v", err)
	}
	if repOnDisk.DupSkipped != 1 || len(repOnDisk.DupList) != 1 || !strings.Contains(repOnDisk.DupList[0], pB) {
		t.Errorf("落盘报告 = %+v, want DupSkipped=1 且 DupList 含 %s", repOnDisk, pB)
	}
}

// jsonEmptyArray 断言解码后的 JSON 字段是空数组 [] 而非 null：null/缺失解码为 nil → false。
func jsonEmptyArray(v any) bool {
	l, ok := v.([]any)
	return ok && len(l) == 0
}

// TestOrganizeJSONEmptyArraysNotNull Critical [95] 回归：Go nil slice 序列化为 JSON null，前端对
// failed_list/dup_list/detail/groups/pending/duplicates/batches 直接 .length/.map 必现
// TypeError 渲染崩溃——空目录预览、执行成功零失败、undo 全成功三条主路径的所有列表字段都必须输出 []。
func TestOrganizeJSONEmptyArraysNotNull(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}

	// 空目录预览：groups/pending/duplicates 均为 [] 非 null
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/preview", opts); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("空目录 preview 状态码异常, want 202")
	}
	st := pollOrganizeStatus(t, s, "preview_done")
	pv := jsonMap(st["preview"])
	if pv == nil {
		t.Fatalf("preview_done 缺少 preview 字段: %v", st)
	}
	for _, k := range []string{"groups", "pending", "duplicates"} {
		if !jsonEmptyArray(pv[k]) {
			t.Errorf("空预览的 preview.%s = %v (%T), want JSON [] 非 null", k, pv[k], pv[k])
		}
	}

	// 执行成功零失败：status 报告与落盘报告的 failed_list/dup_list 均为 []
	writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID, _ := m["operation_id"].(string)
	st = pollOrganizeStatus(t, s, "done")
	rep := jsonMap(st["report"])
	if rep == nil {
		t.Fatalf("done 缺少 report: %v", st)
	}
	for _, k := range []string{"failed_list", "dup_list"} {
		if !jsonEmptyArray(rep[k]) {
			t.Errorf("零失败报告的 %s = %v (%T), want JSON [] 非 null", k, rep[k], rep[k])
		}
	}
	rawRep, err := os.ReadFile(filepath.Join(pkgVar, "organize", "reports", opID+".json"))
	if err != nil {
		t.Fatalf("报告文件不存在: %v", err)
	}
	var repMap map[string]any
	if err := json.Unmarshal(rawRep, &repMap); err != nil {
		t.Fatalf("落盘报告 JSON 解析失败: %v", err)
	}
	for _, k := range []string{"failed_list", "dup_list"} {
		if !jsonEmptyArray(repMap[k]) {
			t.Errorf("落盘报告的 %s = %v (%T), want JSON [] 非 null", k, repMap[k], repMap[k])
		}
	}
	// 强退重进回放路径（loadLastOrganizeReport 兜底）同样不吐 null
	s2 := newServer()
	_, st2 := organizeReq(t, s2, http.MethodGet, "/api/organize/status", nil)
	repReplay := jsonMap(st2["report"])
	if repReplay == nil {
		t.Fatalf("回放缺少 report: %v", st2)
	}
	for _, k := range []string{"failed_list", "dup_list"} {
		if !jsonEmptyArray(repReplay[k]) {
			t.Errorf("回放报告的 %s = %v (%T), want JSON [] 非 null", k, repReplay[k], repReplay[k])
		}
	}

	// undo 全成功：undo.detail 为 [] 非 null；批次清空后 batches 为 [] 非 null
	if resp, _ := organizeReq(t, s, http.MethodPost, "/api/organize/undo/"+opID, nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("undo 状态码异常, want 202")
	}
	st = pollOrganizeStatus(t, s, "done")
	un := jsonMap(st["undo"])
	if un == nil {
		t.Fatalf("undo done 缺少 undo 字段: %v", st)
	}
	if !jsonEmptyArray(un["detail"]) {
		t.Errorf("全成功 undo 的 detail = %v (%T), want JSON [] 非 null", un["detail"], un["detail"])
	}
	resp, m = organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK || !jsonEmptyArray(m["batches"]) {
		t.Errorf("空批次列表 batches = %v (%T), want JSON [] 非 null (code=%d)", m["batches"], m["batches"], resp.StatusCode)
	}
}

// TestOrganizeBatchesLegacyNullReport 批次附带的旧版报告（列表字段为 JSON null）经 batches 接口回吐时
// 须兜底为 []：构造含 null 列表的报告落盘 + 对应批次文件 → entry.report 的三个列表均为 [] 非 null。
func TestOrganizeBatchesLegacyNullReport(t *testing.T) {
	s := startOrganizeTestServer(t)
	opID := "20260101-000000-abc"
	if err := os.MkdirAll(filepath.Join(pkgVar, "organize", "history"), 0o755); err != nil {
		t.Fatalf("创建批次目录失败: %v", err)
	}
	if err := os.WriteFile(organizeHistoryPath(opID), []byte("C:\\old\\a.jpg\x1fC:\\KK202605\\a.jpg\n"), 0o644); err != nil {
		t.Fatalf("写入批次文件失败: %v", err)
	}
	legacy := `{"uid":1000,"moved":1,"dup_skipped":0,"pending":0,"failed":0,"failed_list":null,"dup_list":null,"renamed":0,"skipped":0,"skip_list":null}`
	if err := os.MkdirAll(filepath.Dir(organizeReportPath(opID)), 0o755); err != nil {
		t.Fatalf("创建报告目录失败: %v", err)
	}
	if err := os.WriteFile(organizeReportPath(opID), []byte(legacy), 0o644); err != nil {
		t.Fatalf("写入旧版报告失败: %v", err)
	}
	resp, m := organizeReq(t, s, http.MethodGet, "/api/organize/batches", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("batches 状态码 = %d, want 200", resp.StatusCode)
	}
	bs := jsonSlice(m["batches"])
	if len(bs) != 1 {
		t.Fatalf("batches 数 = %d, want 1 (%v)", len(bs), m["batches"])
	}
	rep := jsonMap(jsonMap(bs[0])["report"])
	if rep == nil {
		t.Fatalf("批次摘要缺少 report: %v", bs[0])
	}
	for _, k := range []string{"failed_list", "dup_list"} {
		if !jsonEmptyArray(rep[k]) {
			t.Errorf("旧版 null 报告经 batches 回吐的 %s = %v (%T), want JSON [] 非 null", k, rep[k], rep[k])
		}
	}
}

// ---------- fix round 4：移动前目录权限预检（探测 stub 注入 + Linux 真实 chmod） ----------

// TestOrganizeExecuteProbeFailure 预检失败路径：注入 organizeDirProbe stub 模拟目录权限不足——
// 场景一（全部目录探测失败）：该项直接进 failed_list（文案含源父目录与「源目录无法删除文件（权限不足）」）、
// moved=0、源文件原位、目标目录无副本（预检失败不执行 copy）；
// 场景二（仅目标目录探测失败）：文案为「目标目录无法写入」且同样不动源文件，同时验证按目录缓存——
// 同批两项共用一对目录（源 a/ 与目标 KK202605），探测函数整批只被调用 2 次而非每项重复探测。
func TestOrganizeExecuteProbeFailure(t *testing.T) {
	t.Run("源目录探测失败", func(t *testing.T) {
		s := startOrganizeTestServer(t)
		root := filepath.Clean(t.TempDir())
		src := writeAgedFile(t, filepath.Join(root, "a", "IMG_1234.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
		oldProbe := organizeDirProbe
		organizeDirProbe = func(dir string) error { return fmt.Errorf("权限不足 (模拟)") }
		t.Cleanup(func() { organizeDirProbe = oldProbe })
		opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
		s.runOrganizeExecute(newOperationID(), opts, 1000)
		rep := jsonMap(pollOrganizeStatus(t, s, "done")["report"])
		if jsonInt(rep["moved"]) != 0 || jsonInt(rep["failed"]) != 1 {
			t.Fatalf("report = %v, want moved=0 failed=1", rep)
		}
		fl := jsonSlice(rep["failed_list"])
		if len(fl) != 1 {
			t.Fatalf("failed_list 条数 = %d, want 1 (%v)", len(fl), rep["failed_list"])
		}
		if txt, _ := fl[0].(string); !strings.Contains(txt, "源目录无法删除文件（权限不足）") || !strings.Contains(txt, filepath.Dir(src)) {
			t.Errorf("failed_list[0] = %q, want 含源父目录与「源目录无法删除文件（权限不足）」文案", txt)
		}
		if _, err := os.Lstat(src); err != nil {
			t.Errorf("预检失败不得移动源文件: %s (err=%v)", src, err)
		}
		if _, err := os.Lstat(filepath.Join(root, "KK202605", "IMG_1234.jpg")); !os.IsNotExist(err) {
			t.Errorf("预检失败不得在目标目录产生副本 (err=%v)", err)
		}
	})
	t.Run("仅目标目录探测失败且按目录缓存", func(t *testing.T) {
		s := startOrganizeTestServer(t)
		root := filepath.Clean(t.TempDir())
		p1 := writeAgedFile(t, filepath.Join(root, "a", "IMG_1.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
		p2 := writeAgedFile(t, filepath.Join(root, "a", "IMG_2.jpg"), BuildJPEGWithEXIF("2026:05:21 11:00:00"), time.Hour)
		oldProbe := organizeDirProbe
		calls := 0
		organizeDirProbe = func(dir string) error {
			calls++
			if strings.Contains(filepath.ToSlash(dir), "/KK202605") {
				return fmt.Errorf("只读文件系统 (模拟)")
			}
			return nil
		}
		t.Cleanup(func() { organizeDirProbe = oldProbe })
		opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
		s.runOrganizeExecute(newOperationID(), opts, 1000)
		rep := jsonMap(pollOrganizeStatus(t, s, "done")["report"])
		if jsonInt(rep["moved"]) != 0 || jsonInt(rep["failed"]) != 2 {
			t.Fatalf("report = %v, want moved=0 failed=2", rep)
		}
		fl := jsonSlice(rep["failed_list"])
		if len(fl) != 2 {
			t.Fatalf("failed_list 条数 = %d, want 2 (%v)", len(fl), rep["failed_list"])
		}
		for i, v := range fl {
			if txt, _ := v.(string); !strings.Contains(txt, "目标目录无法写入") || !strings.Contains(txt, filepath.Join(root, "KK202605")) {
				t.Errorf("failed_list[%d] = %q, want 含目标目录与「目标目录无法写入」文案", i, txt)
			}
		}
		if _, err := os.Lstat(p1); err != nil {
			t.Errorf("预检失败不得移动源文件: %s (err=%v)", p1, err)
		}
		if _, err := os.Lstat(p2); err != nil {
			t.Errorf("预检失败不得移动源文件: %s (err=%v)", p2, err)
		}
		if calls != 2 {
			t.Errorf("探测调用次数 = %d, want 2（源目录与目标目录各一次，第二项命中缓存不重复探测）", calls)
		}
	})
}

// TestOrganizeMoveOneSepCheckFirst 分隔符校验必须先于一切会写批次行的分支（审查 [85]）：
// 文件名含 \x1f 在 Linux 合法，若残局闭环分支先记行，undo 解析批次时 From 被截断、还原到错误路径。
// 直调 organizeMoveOne 传含 \x1f 的路径（校验最先返回，不触碰文件系统，Windows 上文件名禁控制字符故无法造真实文件），
// 断言返回错误文案且批次文件一条都不写。
func TestOrganizeMoveOneSepCheckFirst(t *testing.T) {
	s := startOrganizeTestServer(t)
	opID := newOperationID()
	histPath := organizeHistoryPath(opID)
	rep := newOrganizeReport()
	bad := string([]byte{0x1f})
	cache := map[string]error{}
	for _, it := range []organizeItem{
		{From: filepath.Join("root", "a"+bad+"x.jpg"), To: filepath.Join("root", "KK202605", "a"+bad+"x.jpg"), Source: "exif"},
		{From: filepath.Join("root", "ok.jpg"), To: filepath.Join("root", "KK202605", "ok"+bad+".jpg"), Source: "exif"},
	} {
		if msg := s.organizeMoveOne(histPath, it, &rep, cache); msg == "" || !strings.Contains(msg, "批次分隔符") {
			t.Fatalf("organizeMoveOne(%q) = %q, want 含「批次分隔符」的错误文案（From/To 任一侧含 \\x1f 必须最先拒绝）", it.From, msg)
		}
	}
	if _, err := os.Lstat(histPath); !os.IsNotExist(err) {
		t.Errorf("含 \\x1f 的项不得写任何批次行（undo 解析会截断 From 还原错位）: histPath=%s err=%v", histPath, err)
	}
}

// TestOrganizeDirProbeRealChmod 真实 chmod 用例（Linux）：目录拨成 0500（去写位）后探测必须失败、
// 拨回 0700 后恢复成功；root 用户会绕过权限位属环境限制，跳过。Windows 无法用 chmod 构造只读目录，跳过。
func TestOrganizeDirProbeRealChmod(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无法用 chmod 构造只读目录")
	}
	if os.Geteuid() == 0 {
		t.Skip("root 用户绕过权限位，无法构造探测失败")
	}
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) // TempDir 自身清理也需要写位，测完先还原
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod 0500 失败: %v", err)
	}
	if err := organizeDirProbe(dir); err == nil {
		t.Fatalf("0500 目录探测应失败（能读不能写），实际成功")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod 0700 失败: %v", err)
	}
	if err := organizeDirProbe(dir); err != nil {
		t.Errorf("0700 目录探测应成功: %v", err)
	}
}

// TestOrganizeDestSeg 「前缀+日期段」产物目录名判定：按模板长度（year=4/month=6/day=8）匹配纯数字段，
// 「KK待归类」等非日期段、长度不符、含非数字的目录均不判为产物目录。
func TestOrganizeDestSeg(t *testing.T) {
	cases := []struct {
		name, prefix, template string
		want                   string
	}{
		{"KK202605", "KK", "month", "202605"},
		{"KK20260520", "KK", "day", "20260520"},
		{"KK2026", "KK", "year", "2026"},
		{"KK待归类", "KK", "month", ""},
		{"KK2026", "KK", "month", ""},
		{"KK202605", "KK", "day", ""},
		{"KK2026x5", "KK", "month", ""},
		{"202605", "KK", "month", ""},
		{"", "KK", "month", ""},
	}
	for _, c := range cases {
		if got := organizeDestSeg(c.name, c.prefix, c.template); got != c.want {
			t.Errorf("organizeDestSeg(%q, %q, %q) = %q, want %q", c.name, c.prefix, c.template, got, c.want)
		}
	}
}

// TestOrganizeExecuteFinishing 收尾全链路（并小目录 + 清理空目录 + 还原）：min=3 时 KK202605(2张)、
// KK202606(1张) 顺延并入其后的达标目录 KK202607(3张)，尾部无达标目录时 KK202608(1张) 并入最后一个
// 目录 KK202609(2张)；被搬空的源子目录 trip/sub 由「清理旧目录」删除；undo 倒序还原把归档与合并的
// 全部移动（13 对）完整还原回原路径（含重建被删目录），批次全成功后自动删除。
func TestOrganizeExecuteFinishing(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	srcs := []string{
		writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "trip", "d.jpg"), BuildJPEGWithEXIF("2026:05:21 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "b.jpg"), BuildJPEGWithEXIF("2026:06:01 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "c1.jpg"), BuildJPEGWithEXIF("2026:07:01 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "c2.jpg"), BuildJPEGWithEXIF("2026:07:02 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "c3.jpg"), BuildJPEGWithEXIF("2026:07:03 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "sub", "e.jpg"), BuildJPEGWithEXIF("2026:08:01 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "f1.jpg"), BuildJPEGWithEXIF("2026:09:01 10:00:00"), time.Hour),
		writeAgedFile(t, filepath.Join(root, "f2.jpg"), BuildJPEGWithEXIF("2026:09:02 10:00:00"), time.Hour),
	}
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}, CleanEmptyDirs: true, MergeSmallDirs: true, SmallDirMin: 3}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	opID, _ := m["operation_id"].(string)
	st := pollOrganizeStatus(t, s, "done")
	rep := jsonMap(st["report"])
	if rep == nil {
		t.Fatalf("done 缺少 report: %v", st)
	}
	if jsonInt(rep["moved"]) != 9 || jsonInt(rep["merged"]) != 4 || jsonInt(rep["cleaned"]) != 2 || jsonInt(rep["failed"]) != 0 {
		t.Errorf("report = %v, want moved=9 merged=4 cleaned=2 failed=0", rep)
	}
	// 小目录已并入并删除；达标目录与最后一个目录收纳全部文件
	for _, gone := range []string{"KK202605", "KK202606", "KK202608", "trip", "sub"} {
		if _, err := os.Lstat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("收尾后 %s 应不存在 (err=%v)", gone, err)
		}
	}
	for _, dir := range []string{"KK202607", "KK202609"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", dir, err)
		}
		want := 6
		if dir == "KK202609" {
			want = 3
		}
		if len(entries) != want {
			t.Errorf("%s 文件数 = %d, want %d（%v）", dir, len(entries), want, entries)
		}
	}
	// 批次文件含合并移动行：9 归档 + 4 合并 = 13 行
	hist, err := os.ReadFile(filepath.Join(pkgVar, "organize", "history", opID+".txt"))
	if err != nil {
		t.Fatalf("批次文件不存在: %v", err)
	}
	if lines := strings.Count(string(hist), "\x1f"); lines != 13 {
		t.Errorf("批次行数 = %d, want 13（内容=%q）", lines, string(hist))
	}
	// undo：归档+合并的 13 对全部还原回原路径（含重建 trip/sub 与被删小目录）
	resp, m = organizeReq(t, s, http.MethodPost, "/api/organize/undo/"+opID, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("undo 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	st = pollOrganizeStatus(t, s, "done")
	un := jsonMap(st["undo"])
	if un == nil || jsonInt(un["restored"]) != 13 || jsonInt(un["failed"]) != 0 || jsonInt(un["skipped_src_taken"]) != 0 || jsonInt(un["skipped_new_missing"]) != 0 {
		t.Fatalf("undo 结果 = %v, want restored=13 且跳过/失败全零", un)
	}
	if jsonInt(un["cleaned_dirs"]) != 5 {
		t.Errorf("undo cleaned_dirs = %v, want 5（全部产物目录被搬空后清理）", un["cleaned_dirs"])
	}
	for _, p := range srcs {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("还原后原路径应存在: %s (err=%v)", p, err)
		}
	}
	// 还原收尾应把被搬空的产物目录一并清理（trip/sub 中是还原回家的源文件，保留才是正确状态）
	for _, gone := range []string{"KK202605", "KK202606", "KK202607", "KK202608", "KK202609"} {
		if _, err := os.Lstat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("还原后空产物目录 %s 应已清理 (err=%v)", gone, err)
		}
	}
}

// TestOrganizeExecuteFinishingDisabled 收尾开关关闭时不做任何合并/清理：小目录原样保留、源子目录留空壳。
func TestOrganizeExecuteFinishingDisabled(t *testing.T) {
	s := startOrganizeTestServer(t)
	root := filepath.Clean(t.TempDir())
	writeAgedFile(t, filepath.Join(root, "a.jpg"), BuildJPEGWithEXIF("2026:05:20 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "c1.jpg"), BuildJPEGWithEXIF("2026:07:01 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "c2.jpg"), BuildJPEGWithEXIF("2026:07:02 10:00:00"), time.Hour)
	writeAgedFile(t, filepath.Join(root, "trip", "d.jpg"), BuildJPEGWithEXIF("2026:05:21 10:00:00"), time.Hour)
	opts := organizeOptions{Root: root, Prefix: "KK", Template: "month", Recursive: true, Signals: organizeSignals{Exif: true}}
	resp, m := organizeReq(t, s, http.MethodPost, "/api/organize/execute", opts)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("execute 状态码 = %d, want 202 (%v)", resp.StatusCode, m)
	}
	st := pollOrganizeStatus(t, s, "done")
	rep := jsonMap(st["report"])
	if jsonInt(rep["moved"]) != 4 || jsonInt(rep["merged"]) != 0 || jsonInt(rep["cleaned"]) != 0 {
		t.Errorf("report = %v, want moved=4 merged=0 cleaned=0", rep)
	}
	for _, keep := range []string{"KK202605", "KK202607", "trip"} {
		if _, err := os.Lstat(filepath.Join(root, keep)); err != nil {
			t.Errorf("未开收尾时 %s 应保留 (err=%v)", keep, err)
		}
	}
}
