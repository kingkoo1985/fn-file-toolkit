// 文件清理类工具：重复文件扫描、空文件夹扫描、大文件扫描。
// 三个接口均只做只读扫描（需 readable 权限）；删除能力暂不提供（系统回收站接入方案未定，前端按钮提示暂不支持）。
package main

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ---------- 通用 ----------

// skipScanEntry 扫描时跳过隐藏（. 开头）与 fnOS 系统（@ 开头，如 @team/@appdata）的文件和目录。
func skipScanEntry(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "@")
}

// scanStats 一次扫描的统计信息。
type scanStats struct {
	ScannedFiles int   `json:"scanned_files"` // 扫描过的文件总数
	ScannedDirs  int   `json:"scanned_dirs"`  // 扫描过的目录总数（不含根目录）
	ScannedBytes int64 `json:"scanned_bytes"` // 扫描过的文件总字节数
}

// walkFiles 遍历 root 收集常规文件（跳过软链与隐藏/系统条目），回调返回 error 时中断并原样返回。
func walkFiles(root string, onFile func(path string, info fs.FileInfo) error) (scanStats, error) {
	var stats scanStats
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// 单个条目读不到（权限/损坏）时跳过该子树，不影响整体扫描
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path == root {
			return nil
		}
		if skipScanEntry(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			stats.ScannedDirs++
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		stats.ScannedFiles++
		stats.ScannedBytes += info.Size()
		return onFile(path, info)
	})
	return stats, err
}

// parseScanRequest 解析扫描请求 {path: "..."} 并校验目录存在与读权限，失败时已写响应并返回 error。
func (s *server) parseScanRequest(w http.ResponseWriter, r *http.Request, extra func(raw []byte) error) (string, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodySize))
	if err != nil {
		writeError(w, http.StatusBadRequest, "读取请求失败："+err.Error())
		return "", err
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误："+err.Error())
		return "", err
	}
	if extra != nil {
		if err := extra(raw); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return "", err
		}
	}
	if req.Path == "" {
		writeError(w, http.StatusBadRequest, "缺少 path 参数")
		return "", errors.New("missing path")
	}
	st, err := os.Stat(req.Path)
	if err != nil || !st.IsDir() {
		if msg := accessDeniedText(err); msg != "" {
			writeError(w, http.StatusForbidden, msg)
			return "", errors.New("no access")
		}
		writeError(w, http.StatusNotFound, "目录不存在："+req.Path)
		return "", err
	}
	if err := aclRequire(r, req.Path, "readable"); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return "", err
	}
	return req.Path, nil
}

// ---------- 重复文件扫描 ----------

type dedupFileInfo struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Mtime int64  `json:"mtime"`
}

type dedupGroup struct {
	Fingerprint string          `json:"fingerprint"` // 算法:十六进制哈希（基于大小+头/中/尾采样）
	Size        int64           `json:"size"`        // 单个文件字节数（组内一致）
	Count       int             `json:"count"`
	Wasted      int64           `json:"wasted"` // 可释放空间 = Size*(Count-1)
	Files       []dedupFileInfo `json:"files"`
}

// quickHash 计算采样哈希：头/中/尾各 chunk 字节（文件小于 3*chunk 时三段自动覆盖全部内容，等效全量；大于则仅采样，避免全量读取大文件）。
// chunk 由请求的 sample 档位决定（64k/1m/10m），档位越大判断越稳但磁盘读取量越大。
func quickHash(path string, size int64, algo string, chunk int64) (string, error) {
	var h hash.Hash
	switch algo {
	case "sha256":
		h = sha256.New()
	default:
		h = md5.New()
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	// 头部
	if _, err := io.CopyN(h, f, chunk); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	// 中部（文件两倍 chunk 以上才有独立中段）
	if size > 2*chunk {
		if _, err := f.Seek((size-chunk)/2, io.SeekStart); err != nil {
			return "", err
		}
		if _, err := io.CopyN(h, f, chunk); err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
	}
	// 尾部
	if size > chunk {
		if _, err := f.Seek(size-chunk, io.SeekStart); err != nil {
			return "", err
		}
		if _, err := io.CopyN(h, f, chunk); err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
	}
	return algo + ":" + hex.EncodeToString(h.Sum(nil)), nil
}

// apiDedupScan 扫描目录下的重复文件：先按大小分组，同大小组再按采样哈希分组，仅返回重复组（按可释放空间降序）。
// sample 档位决定采样段大小：小于 3*档位的文件三段自动覆盖全部内容（等效全量），大于才仅采样。
func (s *server) apiDedupScan(w http.ResponseWriter, r *http.Request) {
	algo := "md5"
	sampleChunk := int64(64 << 10)
	root, err := s.parseScanRequest(w, r, func(raw []byte) error {
		var req struct {
			Algo   string `json:"algo"`
			Sample string `json:"sample"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return err
		}
		if req.Algo != "" {
			if req.Algo != "md5" && req.Algo != "sha256" {
				return errors.New("algo 仅支持 md5 或 sha256")
			}
			algo = req.Algo
		}
		switch req.Sample {
		case "", "64k":
			sampleChunk = 64 << 10
		case "1m":
			sampleChunk = 1 << 20
		case "10m":
			sampleChunk = 10 << 20
		default:
			return errors.New("sample 仅支持 64k、1m 或 10m")
		}
		return nil
	})
	if err != nil {
		return
	}
	// 第一步：按大小分组（大小不同的必然不同，只有同大小才计算哈希）
	type sizedFile struct {
		path  string
		mtime int64
	}
	bySize := make(map[int64][]sizedFile)
	stats, err := walkFiles(root, func(path string, info fs.FileInfo) error {
		if info.Size() > 0 {
			bySize[info.Size()] = append(bySize[info.Size()], sizedFile{path: path, mtime: info.ModTime().Unix()})
		}
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "扫描中断："+err.Error())
		return
	}
	// 第二步：同大小组内按采样哈希分组，哈希计算失败的文件跳过（下次扫描可重试）
	groups := make([]dedupGroup, 0)
	hashErrCount := 0
	for size, files := range bySize {
		if len(files) < 2 {
			continue
		}
		byHash := make(map[string][]sizedFile)
		for _, sf := range files {
			fp, err := quickHash(sf.path, size, algo, sampleChunk)
			if err != nil {
				hashErrCount++
				continue
			}
			byHash[fp] = append(byHash[fp], sf)
		}
		for fp, hfiles := range byHash {
			if len(hfiles) < 2 {
				continue
			}
			g := dedupGroup{Fingerprint: fp, Size: size, Count: len(hfiles), Wasted: size * int64(len(hfiles)-1)}
			for _, sf := range hfiles {
				g.Files = append(g.Files, dedupFileInfo{Path: sf.path, Name: filepath.Base(sf.path), Mtime: sf.mtime})
			}
			sort.Slice(g.Files, func(i, j int) bool { return naturalLess(g.Files[i].Path, g.Files[j].Path) })
			groups = append(groups, g)
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Wasted != groups[j].Wasted {
			return groups[i].Wasted > groups[j].Wasted
		}
		return groups[i].Fingerprint < groups[j].Fingerprint
	})
	totalWasted := int64(0)
	for _, g := range groups {
		totalWasted += g.Wasted
	}
	writeJSON(w, http.StatusOK, map[string]any{"stats": stats, "groups": groups, "group_count": len(groups), "total_wasted": totalWasted, "hash_error_count": hashErrCount})
}

// ---------- 空文件夹扫描 ----------

type emptyDirInfo struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Kind string `json:"kind"` // empty=完全空；junk=仅含系统垃圾文件（.DS_Store/Thumbs.db/desktop.ini）
}

// junkFileName 判断是否为系统生成的垃圾文件（这些文件存在时目录视为「可清理」）。
func junkFileName(name string) bool {
	switch strings.ToLower(name) {
	case ".ds_store", "thumbs.db", "desktop.ini", ".localized":
		return true
	}
	return false
}

// apiEmptyDirsScan 扫描目录下的空文件夹与「仅含垃圾文件」的文件夹，按路径自然排序返回。
func (s *server) apiEmptyDirsScan(w http.ResponseWriter, r *http.Request) {
	root, err := s.parseScanRequest(w, r, nil)
	if err != nil {
		return
	}
	var dirs []string
	var stats scanStats
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if path == root || !d.IsDir() {
			return nil
		}
		if skipScanEntry(d.Name()) {
			return fs.SkipDir
		}
		stats.ScannedDirs++
		dirs = append(dirs, path)
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "扫描中断："+err.Error())
		return
	}
	out := make([]emptyDirInfo, 0)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		kind := ""
		if len(entries) == 0 {
			kind = "empty"
		} else {
			allJunk := true
			for _, e := range entries {
				if !junkFileName(e.Name()) {
					allJunk = false
					break
				}
			}
			if allJunk {
				kind = "junk"
			}
		}
		if kind != "" {
			out = append(out, emptyDirInfo{Path: dir, Name: filepath.Base(dir), Kind: kind})
		}
	}
	sort.Slice(out, func(i, j int) bool { return naturalLess(out[i].Path, out[j].Path) })
	writeJSON(w, http.StatusOK, map[string]any{"stats": stats, "dirs": out, "dir_count": len(out)})
}

// ---------- 大文件扫描 ----------

type largeFileInfo struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

// apiLargeFilesScan 扫描目录下大于指定大小（MB）的文件，按大小降序返回。
func (s *server) apiLargeFilesScan(w http.ResponseWriter, r *http.Request) {
	minSizeMB := int64(100)
	root, err := s.parseScanRequest(w, r, func(raw []byte) error {
		var req struct {
			MinSizeMB *int64 `json:"min_size_mb"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return err
		}
		if req.MinSizeMB != nil {
			if *req.MinSizeMB < 1 || *req.MinSizeMB > 1024*1024 {
				return errors.New("min_size_mb 需在 1 ~ 1048576 之间")
			}
			minSizeMB = *req.MinSizeMB
		}
		return nil
	})
	if err != nil {
		return
	}
	minSize := minSizeMB << 20
	var files []largeFileInfo
	stats, err := walkFiles(root, func(path string, info fs.FileInfo) error {
		if info.Size() >= minSize {
			files = append(files, largeFileInfo{Path: path, Name: filepath.Base(path), Size: info.Size(), Mtime: info.ModTime().Unix()})
		}
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "扫描中断："+err.Error())
		return
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Size != files[j].Size {
			return files[i].Size > files[j].Size
		}
		return naturalLess(files[i].Path, files[j].Path)
	})
	totalSize := int64(0)
	for _, f := range files {
		totalSize += f.Size
	}
	writeJSON(w, http.StatusOK, map[string]any{"stats": stats, "files": files, "file_count": len(files), "total_size": totalSize})
}
