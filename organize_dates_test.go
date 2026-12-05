package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestParseFilenameDate 验证文件名时间戳解析：字面模式断言年月日时分秒（不做时区换算），毫秒模式断言与 UnixMilli 换算结果相等。
func TestParseFilenameDate(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want time.Time
		ok   bool
	}{
		{"IMG 紧凑日期下划线时间", "IMG_20261105_083147.jpg", time.Date(2026, 11, 5, 8, 31, 47, 0, time.UTC), true},
		{"微信图片 14 位连续数字", "微信图片_20261105083147.jpg", time.Date(2026, 11, 5, 8, 31, 47, 0, time.UTC), true},
		{"Screenshot 全短横线 6 段", "Screenshot_2026-11-05-08-31-47.png", time.Date(2026, 11, 5, 8, 31, 47, 0, time.UTC), true},
		{"VID 全下划线 6 段", "VID_2026_11_05_08_31_47.mp4", time.Date(2026, 11, 5, 8, 31, 47, 0, time.UTC), true},
		{"无前缀全下划线 6 段", "2021_11_05_20_31_47.jpg", time.Date(2021, 11, 5, 20, 31, 47, 0, time.UTC), true},
		{"日期时间短横线分隔", "20211105-083147.jpg", time.Date(2021, 11, 5, 8, 31, 47, 0, time.UTC), true},
		{"毫秒 字母前缀", "mmexport1636086706593.jpg", time.UnixMilli(1636086706593), true},
		{"毫秒 纯 13 位数字", "1636086706593.jpg", time.UnixMilli(1636086706593), true},
		{"DSC 编号不命中", "DSC_0123.jpg", time.Time{}, false},
		{"IMG 四位编号不命中", "IMG_1234.CR2", time.Time{}, false},
		{"空串不命中", "", time.Time{}, false},
		{"Screenshot 无时间数字不命中", "Screenshot_xxx.png", time.Time{}, false},
		{"订单号 8 位数字不命中", "12345678.jpg", time.Time{}, false},
		{"8 位数字年份段非法不命中", "09121209.jpg", time.Time{}, false},
		{"14 位以上数字不命中毫秒", "20991331235959.jpg", time.Time{}, false},
		{"月份越界不命中", "IMG_20261305_083147.jpg", time.Time{}, false},
		{"小时 25 越界不命中", "IMG_20261105_253147.jpg", time.Time{}, false},
		{"分钟 61 越界不命中", "2021_11_05_20_61_47.jpg", time.Time{}, false},
		{"2 月 30 日溢出不命中", "2021_02_30_08_31_47.jpg", time.Time{}, false},
	}
	for _, c := range cases {
		got, ok := parseFilenameDate(c.in)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("%s: parseFilenameDate(%q) = (%v, %v), want (%v, %v)", c.name, c.in, got, ok, c.want, c.ok)
		}
	}
}

// TestParseDirDate 验证目录名日期解析：只认精确格式（可带任意后缀），年月格式取该月 1 日，纯年与模糊名不认。
func TestParseDirDate(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want time.Time
		ok   bool
	}{
		{"紧凑完整日期", "20260512", time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC), true},
		{"紧凑年月", "202605", time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), true},
		{"短横线完整日期", "2026-05-12", time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC), true},
		{"短横线年月", "2026-05", time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), true},
		{"紧凑完整日期带后缀", "20260512备份", time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC), true},
		{"短横线完整日期带后缀", "2026-05-12 出游", time.Date(2026, 5, 12, 0, 0, 0, 0, time.UTC), true},
		{"模糊名不命中", "2019国庆", time.Time{}, false},
		{"纯年份不命中", "2026", time.Time{}, false},
		{"3 位数字不命中", "123", time.Time{}, false},
		{"非法月日不命中", "20261332", time.Time{}, false},
		{"年份不在窗口不命中", "12345678", time.Time{}, false},
		{"7 位数字订单号形态不命中", "2026051", time.Time{}, false},
		{"年月加数字后缀不命中", "2026-0512", time.Time{}, false},
		{"9 位数字订单号形态不命中", "202605121", time.Time{}, false},
		{"空串不命中", "", time.Time{}, false},
	}
	for _, c := range cases {
		got, ok := parseDirDate(c.in)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("%s: parseDirDate(%q) = (%v, %v), want (%v, %v)", c.name, c.in, got, ok, c.want, c.ok)
		}
	}
}

// ---- EXIF 日期读取测试与构造 helper ----

// buildTIFF 构造最小 TIFF 载荷：字节序由 order 决定；IFD0 含 DateTime(0x0132，dt 非空时写入)与
// Exif SubIFD 指针(0x8769，orig 非空时写入)，SubIFD 含 DateTimeOriginal(0x9003)。
func buildTIFF(order binary.ByteOrder, dt, orig string) []byte {
	type tiffEntry struct {
		tag   uint16
		typ   uint16
		cnt   uint32
		str   string
		isPtr bool
	}
	var entries []tiffEntry
	if dt != "" {
		entries = append(entries, tiffEntry{tag: 0x0132, typ: 2, cnt: uint32(len(dt) + 1), str: dt})
	}
	if orig != "" {
		entries = append(entries, tiffEntry{tag: 0x8769, typ: 4, cnt: 1, isPtr: true})
	}
	ifd0Off := 8
	ifd0Size := 2 + 12*len(entries) + 4
	dtValOff := ifd0Off + ifd0Size
	subOff := dtValOff
	if dt != "" {
		subOff += len(dt) + 1
	}
	origValOff := subOff + 2 + 12 + 4
	total := origValOff
	if orig != "" {
		total += len(orig) + 1
	}
	b := make([]byte, total)
	if order == binary.LittleEndian {
		copy(b[0:4], "II\x2a\x00")
	} else {
		copy(b[0:4], "MM\x00\x2a")
	}
	order.PutUint32(b[4:8], uint32(ifd0Off))
	order.PutUint16(b[ifd0Off:ifd0Off+2], uint16(len(entries)))
	for i, e := range entries {
		en := ifd0Off + 2 + i*12
		order.PutUint16(b[en:en+2], e.tag)
		order.PutUint16(b[en+2:en+4], e.typ)
		order.PutUint32(b[en+4:en+8], e.cnt)
		if e.isPtr {
			order.PutUint32(b[en+8:en+12], uint32(subOff))
		} else {
			order.PutUint32(b[en+8:en+12], uint32(dtValOff))
			copy(b[dtValOff:dtValOff+len(e.str)+1], e.str+"\x00")
		}
	}
	order.PutUint32(b[ifd0Off+ifd0Size-4:ifd0Off+ifd0Size], 0) // 下一 IFD 指针置零
	if orig != "" {
		order.PutUint16(b[subOff:subOff+2], 1)
		order.PutUint16(b[subOff+2:subOff+4], 0x9003)
		order.PutUint16(b[subOff+4:subOff+6], 2)
		order.PutUint32(b[subOff+6:subOff+10], uint32(len(orig)+1))
		order.PutUint32(b[subOff+10:subOff+14], uint32(origValOff))
		order.PutUint32(b[subOff+14:subOff+18], 0)
		copy(b[origValOff:origValOff+len(orig)+1], orig+"\x00")
	}
	return b
}

// wrapJPEG 用 SOI + APP1(Exif\0\0 + TIFF) + EOI 包出最小 JPEG。
func wrapJPEG(tiff []byte) []byte {
	payload := append([]byte("Exif\x00\x00"), tiff...)
	out := make([]byte, 0, 4+2+len(payload)+2)
	out = append(out, 0xFF, 0xD8, 0xFF, 0xE1)
	segLen := make([]byte, 2)
	binary.BigEndian.PutUint16(segLen, uint16(2+len(payload)))
	out = append(out, segLen...)
	out = append(out, payload...)
	return append(out, 0xFF, 0xD9)
}

// BuildJPEGWithEXIF 生成 DateTime 与 DateTimeOriginal 同为 dateStr 的最小 JPEG，供本包与集成测试复用。
func BuildJPEGWithEXIF(dateStr string) []byte {
	return wrapJPEG(buildTIFF(binary.LittleEndian, dateStr, dateStr))
}

// heicBox 拼 ISO BMFF box：大端 u32 长度 + 4 字节类型 + 载荷。
func heicBox(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

// buildHEIC 构造最小 HEIC：ftyp(heic) + meta(FullBox，内含 iinf[infe v2 的 Exif item] 与 iloc v0) + mdat(TIFF 载荷)。
func buildHEIC(tiff []byte) []byte {
	buildIlocV0 := func(exifOff uint32) []byte {
		p := make([]byte, 22)
		p[4] = 0x44                             // offset_size=4、length_size=4
		binary.BigEndian.PutUint16(p[6:8], 1)   // item_count
		binary.BigEndian.PutUint16(p[8:10], 1)  // item_ID
		binary.BigEndian.PutUint16(p[12:14], 1) // extent_count
		binary.BigEndian.PutUint32(p[14:18], exifOff)
		binary.BigEndian.PutUint32(p[18:22], uint32(len(tiff)))
		return heicBox("iloc", p)
	}
	return assembleHEIC(tiff, buildIlocV0)
}

// buildHEICIdat 构造 iloc version 1 且 construction_method=1（idat 偏移）的 HEIC：extent 偏移故意仍写
// 指向有效 TIFF 的文件绝对偏移，用于负例——method=1 的 item 必须被拒绝，而非被误当文件绝对偏移读出日期。
func buildHEICIdat(tiff []byte) []byte {
	buildIlocV1 := func(exifOff uint32) []byte {
		p := make([]byte, 24)
		p[0] = 1                                // iloc version 1
		p[4] = 0x44                             // offset_size=4、length_size=4
		binary.BigEndian.PutUint16(p[6:8], 1)   // item_count
		binary.BigEndian.PutUint16(p[8:10], 1)  // item_ID
		binary.BigEndian.PutUint16(p[10:12], 1) // reserved(12bit)=0 + construction_method=1
		binary.BigEndian.PutUint16(p[14:16], 1) // extent_count
		binary.BigEndian.PutUint32(p[16:20], exifOff)
		binary.BigEndian.PutUint32(p[20:24], uint32(len(tiff)))
		return heicBox("iloc", p)
	}
	return assembleHEIC(tiff, buildIlocV1)
}

// buildHEICV1Index 构造 iloc version 1 且 index_size=2、construction_method=0（文件绝对偏移）的 HEIC：
// 每个 extent 前带 2 字节 extent_index（写垃圾值 0xABCD）。按 ISO 14496-12，extent_index 的存在条件是
// v1/v2 且 index_size>0（与 method 无关）——解析必须先跳过它再读 offset/length，才能取到正确 EXIF 偏移。
func buildHEICV1Index(tiff []byte) []byte {
	buildIlocV1Idx := func(exifOff uint32) []byte {
		p := make([]byte, 26)
		p[0] = 1                                // iloc version 1
		p[4] = 0x44                             // offset_size=4、length_size=4
		p[5] = 0x02                             // base_offset_size=0、index_size=2
		binary.BigEndian.PutUint16(p[6:8], 1)   // item_count
		binary.BigEndian.PutUint16(p[8:10], 1)  // item_ID
		binary.BigEndian.PutUint16(p[10:12], 0) // reserved(12bit)=0 + construction_method=0（文件绝对偏移）
		binary.BigEndian.PutUint16(p[14:16], 1) // extent_count
		binary.BigEndian.PutUint16(p[16:18], 0xABCD) // extent_index（垃圾值：误当 offset 一部分即解析错位）
		binary.BigEndian.PutUint32(p[18:22], exifOff)
		binary.BigEndian.PutUint32(p[22:26], uint32(len(tiff)))
		return heicBox("iloc", p)
	}
	return assembleHEIC(tiff, buildIlocV1Idx)
}

// TestReadEXIFDateHEICIndexSize iloc v1 + index_size=2 + method=0 的 HEIC 必须先跳过 extent_index 再读偏移
// （审查 [80]：跳过条件按 ISO 14496-12 是 index_size>0，与 construction_method 无关）。
// 修复前不跳垃圾 index 字段 → offset 读到 0xABCD 拼接值 → 越界或错位 → EXIF 丢失走降级链。
func TestReadEXIFDateHEICIndexSize(t *testing.T) {
	p := filepath.Join(t.TempDir(), "idx.heic")
	if err := os.WriteFile(p, buildHEICV1Index(buildTIFF(binary.LittleEndian, "", "2026:05:20 10:00:00")), 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	got, ok := readEXIFDate(p)
	want := time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)
	if !ok || !got.Equal(want) {
		t.Errorf("readEXIFDate(index_size=2) = %v ok=%v, want %v（extent_index 未按规格跳过）", got, ok, want)
	}
}

// assembleHEIC 组装 ftyp + meta[iinf 的 Exif item + iloc(由参数构造)] + mdat(TIFF 载荷)；
// iloc 记录文件绝对偏移，先用占位 0 探出 meta 总长（两遍仅偏移值不同、长度一致）再回填真实偏移。
func assembleHEIC(tiff []byte, buildIloc func(exifOff uint32) []byte) []byte {
	ftypPayload := make([]byte, 12)
	copy(ftypPayload, "heic")
	copy(ftypPayload[8:12], "mif1")
	ftyp := heicBox("ftyp", ftypPayload)

	infePayload := make([]byte, 12)
	infePayload[0] = 2                              // infe version 2：显式 item_type
	binary.BigEndian.PutUint16(infePayload[4:6], 1) // item_ID
	copy(infePayload[8:12], "Exif")
	infe := heicBox("infe", infePayload)

	iinfPayload := make([]byte, 6, 6+len(infe))
	binary.BigEndian.PutUint16(iinfPayload[4:6], 1) // entry_count
	iinf := heicBox("iinf", append(iinfPayload, infe...))

	probeMeta := heicBox("meta", append(append([]byte{0, 0, 0, 0}, iinf...), buildIloc(0)...))
	meta := heicBox("meta", append(append([]byte{0, 0, 0, 0}, iinf...), buildIloc(uint32(len(ftyp)+len(probeMeta)+8))...))

	out := bytes.Buffer{}
	out.Write(ftyp)
	out.Write(meta)
	out.Write(heicBox("mdat", tiff))
	return out.Bytes()
}

// TestReadEXIFDate 验证 EXIF 拍摄时间读取：DateTimeOriginal 优先/DateTime 回落、三类脏值白名单精确命中、
// 字节序、JPEG/HEIC 双格式与非图片/截断防御。
func TestReadEXIFDate(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
		return p
	}
	good := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	cases := []struct {
		name string
		path string
		want time.Time
		ok   bool
	}{
		{"JPEG DateTimeOriginal 优先于 DateTime", write("01.jpg", wrapJPEG(buildTIFF(binary.LittleEndian, "2001:02:03 04:05:06", "2024:05:06 07:08:09"))), good, true},
		{"JPEG 仅 DateTime 回落", write("02.jpg", wrapJPEG(buildTIFF(binary.LittleEndian, "2024:05:06 07:08:09", ""))), good, true},
		{"JPEG 仅 DateTimeOriginal", write("03.jpg", wrapJPEG(buildTIFF(binary.LittleEndian, "", "2024:05:06 07:08:09"))), good, true},
		{"JPEG 两值同（导出 helper）", write("04.jpg", BuildJPEGWithEXIF("2024:05:06 07:08:09")), good, true},
		{"JPEG 大头字节序 MM", write("05.jpg", wrapJPEG(buildTIFF(binary.BigEndian, "2001:02:03 04:05:06", "2024:05:06 07:08:09"))), good, true},
		{"脏值 全零占位判无效", write("06.jpg", BuildJPEGWithEXIF("0000:00:00 00:00:00")), time.Time{}, false},
		{"脏值 Unix epoch 整点判无效", write("07.jpg", BuildJPEGWithEXIF("1970:01:01 00:00:00")), time.Time{}, false},
		{"脏值 Unix epoch 带时刻判无效", write("08.jpg", BuildJPEGWithEXIF("1970:01:01 12:34:56")), time.Time{}, false},
		{"脏值 Apple epoch 判无效", write("09.jpg", BuildJPEGWithEXIF("1904:01:01 00:00:00")), time.Time{}, false},
		{"白名单精确 1970:01:02 照常返回", write("10.jpg", BuildJPEGWithEXIF("1970:01:02 00:00:00")), time.Date(1970, 1, 2, 0, 0, 0, 0, time.UTC), true},
		{"白名单精确 1904:01:02 照常返回", write("11.jpg", BuildJPEGWithEXIF("1904:01:02 03:04:05")), time.Date(1904, 1, 2, 3, 4, 5, 0, time.UTC), true},
		{"非法时间字符串判无效", write("12.jpg", BuildJPEGWithEXIF("2024:13:06 07:08:09")), time.Time{}, false},
		{"非 JPEG 纯文本判无效", write("13.jpg", []byte("这不是图片，只是一段文本内容")), time.Time{}, false},
		{"JPEG 无 EXIF 段判无效", write("14.jpg", []byte{0xFF, 0xD8, 0xFF, 0xD9}), time.Time{}, false},
		{"JPEG 段截断判无效", write("15.jpg", BuildJPEGWithEXIF("2024:05:06 07:08:09")[:20]), time.Time{}, false},
		{"HEIC DateTimeOriginal 命中", write("16.heic", buildHEIC(buildTIFF(binary.LittleEndian, "2001:02:03 04:05:06", "2024:05:06 07:08:09"))), good, true},
		{"HEIC 脏值 Unix epoch 判无效", write("17.heic", buildHEIC(buildTIFF(binary.LittleEndian, "1970:01:01 00:00:00", "1970:01:01 00:00:00"))), time.Time{}, false},
		{"HEIC 仅 DateTime 回落", write("18.heic", buildHEIC(buildTIFF(binary.LittleEndian, "2024:05:06 07:08:09", ""))), good, true},
		{"HEIC iloc construction_method=1(idat) 判无效", write("19.heic", buildHEICIdat(buildTIFF(binary.LittleEndian, "2024:05:06 07:08:09", "2024:05:06 07:08:09"))), time.Time{}, false},
		{"文件不存在判无效", filepath.Join(dir, "不存在.jpg"), time.Time{}, false},
	}
	for _, c := range cases {
		got, ok := readEXIFDate(c.path)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("%s: readEXIFDate(%q) = (%v, %v), want (%v, %v)", c.name, c.path, got, ok, c.want, c.ok)
		}
	}
}

// ---- 视频元数据日期读取测试与构造 helper ----

// mp4FTYP 最小 ftyp box：major brand isom、minor version 1。
func mp4FTYP() []byte {
	return heicBox("ftyp", []byte("isom\x00\x00\x00\x01"))
}

// assembleMP4 拼 ftyp + moov[参数给出的 mvhd box] 的最小 mp4 字节序列。
func assembleMP4(mvhd []byte) []byte {
	return append(mp4FTYP(), heicBox("moov", mvhd)...)
}

// buildMP4WithMvhd 构造 mvhd version 0（creation_time 为 32 位秒）的最小 mp4：ftyp + moov/mvhd，
// 载荷含 version/flags、creation/modification time、timescale、duration 共 20 字节。
func buildMP4WithMvhd(creationSec uint64) []byte {
	p := make([]byte, 20)
	binary.BigEndian.PutUint32(p[4:8], uint32(creationSec))  // creation_time
	binary.BigEndian.PutUint32(p[8:12], uint32(creationSec)) // modification_time
	binary.BigEndian.PutUint32(p[12:16], 1000)               // timescale
	binary.BigEndian.PutUint32(p[16:20], 60000)              // duration
	return assembleMP4(heicBox("mvhd", p))
}

// buildMP4WithMvhdV1 构造 mvhd version 1（creation_time 为 64 位秒）的变体，载荷共 32 字节。
func buildMP4WithMvhdV1(creationSec uint64) []byte {
	p := make([]byte, 32)
	p[0] = 1 // version 1
	binary.BigEndian.PutUint64(p[4:12], creationSec)
	binary.BigEndian.PutUint64(p[12:20], creationSec)
	binary.BigEndian.PutUint32(p[20:24], 1000)
	binary.BigEndian.PutUint64(p[24:32], 60000)
	return assembleMP4(heicBox("mvhd", p))
}

// boxWithLargeSize 将 box 重打包为 size==1 的 16 字节头形式（64 位 largesize），载荷不变，验证扩展尺寸解析；
// largesize 是新 box 总长（旧总长 + 多出的 8 字节扩展头）。
func boxWithLargeSize(box []byte) []byte {
	out := make([]byte, 8+len(box))
	binary.BigEndian.PutUint32(out[0:4], 1)
	copy(out[4:8], box[4:8])
	binary.BigEndian.PutUint64(out[8:16], uint64(len(out)))
	copy(out[16:], box[8:])
	return out
}

// buildMP4MvhdAfterOtherBox 构造 moov 内 mvhd 之前有其他子 box 的 mp4：伪 skip box 的载荷前 8 字节
// 刻意做成与 mvhd version 0 相同的布局（首字节 0 + 偏移 4 处一个不同的时间值），用于验证内层遍历
// 按 box 类型过滤、不会把非 mvhd box 的字节误当 creation_time 采信。
func buildMP4MvhdAfterOtherBox(otherSec, mvhdSec uint64) []byte {
	skipPayload := make([]byte, 20)
	binary.BigEndian.PutUint32(skipPayload[4:8], uint32(otherSec)) // 与 mvhd v0 的 creation_time 同偏移
	skip := heicBox("skip", skipPayload)
	return append(mp4FTYP(), heicBox("moov", append(skip, heicBox("mvhd", func() []byte {
		p := make([]byte, 20)
		binary.BigEndian.PutUint32(p[4:8], uint32(mvhdSec))
		return p
	}())...))...)
}

// withLargeSizeMoov 把最小 mp4（moov 是最后一个 box）中的 moov 重打包为 64 位扩展 size 头，其余不变。
func withLargeSizeMoov(mp4 []byte) []byte {
	ftypLen := int(binary.BigEndian.Uint32(mp4[0:4]))
	return append(append([]byte{}, mp4[:ftypLen]...), boxWithLargeSize(mp4[ftypLen:])...)
}

// TestReadVideoDate 验证 mp4/mov mvhd creation_time 读取：v0/v1 双版本、1904 epoch 换算为 time.Local、
// creation_time==0、版本未知、64 位扩展 size、截断与非视频文件防御。
func TestReadVideoDate(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
		return p
	}
	unixSec := int64(1730000000) // 绝对时刻 2024-10-27 附近，换算断言与时区无关
	want := time.Unix(unixSec, 0).Local()
	creationSec := uint64(unixSec) + mp4EpochSecs
	full := buildMP4WithMvhd(creationSec)
	badVerPayload := make([]byte, 20)
	badVerPayload[0] = 2 // 未知版本
	binary.BigEndian.PutUint32(badVerPayload[4:8], uint32(creationSec))
	unknownVer := assembleMP4(heicBox("mvhd", badVerPayload))
	cases := []struct {
		name string
		path string
		want time.Time
		ok   bool
	}{
		{"mvhd v0 32 位秒命中", write("01.mp4", full), want, true},
		{"mvhd v0 creation_time 为 0 判无效", write("02.mp4", buildMP4WithMvhd(0)), time.Time{}, false},
		{"mvhd v1 64 位秒命中", write("03.mp4", buildMP4WithMvhdV1(creationSec)), want, true},
		{"mvhd v1 creation_time 为 0 判无效", write("04.mp4", buildMP4WithMvhdV1(0)), time.Time{}, false},
		{"moov size==1 64 位扩展 size 命中", write("05.mp4", withLargeSizeMoov(full)), want, true},
		{"mvhd 前有伪 FullBox 不误采其时间", write("06.mp4", buildMP4MvhdAfterOtherBox(uint64(int64(978307200)+mp4EpochSecs), creationSec)), want, true},
		{"mvhd 版本未知判无效", write("07.mp4", unknownVer), time.Time{}, false},
		{"moov 头截断判无效", write("08.mp4", full[:20]), time.Time{}, false},
		{"mvhd 载荷截断判无效", write("09.mp4", full[:len(full)-6]), time.Time{}, false},
		{"非 mp4 纯文本判无效", write("10.mp4", []byte("这不是视频，只是一段文本内容")), time.Time{}, false},
		{"无 moov 判无效", write("11.mp4", mp4FTYP()), time.Time{}, false},
		{"文件不存在判无效", filepath.Join(dir, "不存在.mp4"), time.Time{}, false},
	}
	for _, c := range cases {
		got, ok := readVideoDate(c.path)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("%s: readVideoDate(%q) = (%v, %v), want (%v, %v)", c.name, c.path, got, ok, c.want, c.ok)
		}
	}
}

// ---- F2 有界 IO 窗口测试：EXIF 头窗回退/降级 与 视频 moov-at-end 尾窗 ----

// buildHEICPadExif 构造 Exif item 的 mdat 被推到 padLen 字节填充之后的 HEIC：ftyp + meta + pad + mdat，
// iloc 的 extent 绝对偏移指向填充之后的 mdat 载荷——用于验证头窗（1MB）定位不到载荷时的回退/降级行为。
func buildHEICPadExif(tiff []byte, padLen int) []byte {
	ftypPayload := make([]byte, 12)
	copy(ftypPayload, "heic")
	copy(ftypPayload[8:12], "mif1")
	ftyp := heicBox("ftyp", ftypPayload)

	infePayload := make([]byte, 12)
	infePayload[0] = 2                              // infe version 2：显式 item_type
	binary.BigEndian.PutUint16(infePayload[4:6], 1) // item_ID
	copy(infePayload[8:12], "Exif")
	infe := heicBox("infe", infePayload)
	iinfPayload := make([]byte, 6, 6+len(infe))
	binary.BigEndian.PutUint16(iinfPayload[4:6], 1) // entry_count
	iinf := heicBox("iinf", append(iinfPayload, infe...))

	buildIloc := func(exifOff uint32) []byte {
		p := make([]byte, 22)
		p[4] = 0x44                             // offset_size=4、length_size=4
		binary.BigEndian.PutUint16(p[6:8], 1)   // item_count
		binary.BigEndian.PutUint16(p[8:10], 1)  // item_ID
		binary.BigEndian.PutUint16(p[12:14], 1) // extent_count
		binary.BigEndian.PutUint32(p[14:18], exifOff)
		binary.BigEndian.PutUint32(p[18:22], uint32(len(tiff)))
		return heicBox("iloc", p)
	}
	// 两遍探位：先用占位 0 探出 meta 总长（两遍仅偏移值不同、长度一致）再回填含填充的真实偏移
	probeMeta := heicBox("meta", append(append([]byte{0, 0, 0, 0}, iinf...), buildIloc(0)...))
	meta := heicBox("meta", append(append([]byte{0, 0, 0, 0}, iinf...), buildIloc(uint32(len(ftyp)+len(probeMeta)+padLen+8))...))

	out := bytes.Buffer{}
	out.Write(ftyp)
	out.Write(meta)
	out.Write(bytes.Repeat([]byte{0x55}, padLen))
	out.Write(heicBox("mdat", tiff))
	return out.Bytes()
}

// TestReadEXIFDateHeadWindow F2 EXIF 头窗 IO 策略：JPEG EXIF 段在头窗内即可解析（文件 >1MB 不整读）；
// HEIC 的 Exif item 越出头窗（1MB）且文件 ≤64MB 时回退全量读兜底仍取到日期；文件超过回退上限
//（测试注入缩小 exifFullReadLimit 模拟 GB 级 HEIC）则放弃本信号降级返回 false。
func TestReadEXIFDateHeadWindow(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
		return p
	}
	want := time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)

	// JPEG >1MB：EXIF 段紧随 SOI 在头窗内，尾部追加 1.5MB 垃圾不影响头窗命中
	bigJPEG := append(BuildJPEGWithEXIF("2026:05:20 10:00:00"), bytes.Repeat([]byte{0xAA}, 1536*1024)...)
	if got, ok := readEXIFDate(write("big.jpg", bigJPEG)); !ok || !got.Equal(want) {
		t.Errorf("大 JPEG 头窗解析 = (%v, %v), want (%v, true)", got, ok, want)
	}
	// HEIC Exif item 越出头窗（1MB+128KB 填充把 mdat 推出窗外），文件约 1.1MB < 64MB：回退全量读仍命中
	farHEIC := buildHEICPadExif(buildTIFF(binary.LittleEndian, "2026:05:20 10:00:00", "2026:05:20 10:00:00"), (1<<20)+128*1024)
	if got, ok := readEXIFDate(write("far.heic", farHEIC)); !ok || !got.Equal(want) {
		t.Errorf("Exif item 越出头窗的 HEIC = (%v, %v), want (%v, true)（≤64MB 应回退全量读）", got, ok, want)
	}
	// 同布局但文件超过回退上限（注入缩小上限模拟 GB 级 HEIC）：放弃本信号降级
	oldLimit := exifFullReadLimit
	exifFullReadLimit = int64(1 << 20)
	defer func() { exifFullReadLimit = oldLimit }()
	if got, ok := readEXIFDate(write("far2.heic", farHEIC)); ok {
		t.Errorf("超过回退上限时应降级返回 false, got (%v, true)", got)
	}
}

// buildMP4MvhdAtEnd moov-at-end（非 faststart）布局：ftyp + 大 mdat + moov[mvhd]，
// mdat 载荷为 padLen 字节填充，把 moov 推出 2MB 头窗、完整落进 2MB 尾窗。
func buildMP4MvhdAtEnd(creationSec uint64, padLen int) []byte {
	p := make([]byte, 20)
	binary.BigEndian.PutUint32(p[4:8], uint32(creationSec))
	moov := heicBox("moov", heicBox("mvhd", p))
	out := append(mp4FTYP(), heicBox("mdat", bytes.Repeat([]byte{0x55}, padLen))...)
	return append(out, moov...)
}

// TestReadVideoDateMvhdAtEnd F2 视频头尾窗 IO 策略：moov 在文件尾部且文件 >2MB 头窗——头窗按 box 边界
// 遍历找不到 moov（mdat 尺寸越窗），尾窗扫 "moov" 签名定位完整 moov 后取到日期；小文件（整体已在头窗内）
// moov 在尾不受影响；moov 在文件中部且越出双窗的布局按降级处理返回 false（不越界读）。
func TestReadVideoDateMvhdAtEnd(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
		return p
	}
	unixSec := int64(1730000000)
	want := time.Unix(unixSec, 0).Local()
	creationSec := uint64(unixSec) + mp4EpochSecs

	// 大文件：mdat 填充 2MB+128KB，moov 完整落在尾窗内 → 尾窗签名扫描命中
	if got, ok := readVideoDate(write("big.mp4", buildMP4MvhdAtEnd(creationSec, (2<<20)+128*1024))); !ok || !got.Equal(want) {
		t.Errorf("moov-at-end 大文件 = (%v, %v), want (%v, true)", got, ok, want)
	}
	// 小文件（<2MB）moov 在尾：头窗即全量，box 边界遍历直接命中
	if got, ok := readVideoDate(write("small.mp4", buildMP4MvhdAtEnd(creationSec, 1024))); !ok || !got.Equal(want) {
		t.Errorf("moov-at-end 小文件 = (%v, %v), want (%v, true)", got, ok, want)
	}
	// moov 在文件中部（前后各 3MB mdat，头尾 2MB 窗均够不到）：按降级处理返回 false
	p := make([]byte, 20)
	binary.BigEndian.PutUint32(p[4:8], uint32(creationSec))
	mid := append(mp4FTYP(), heicBox("mdat", bytes.Repeat([]byte{0x55}, 3<<20))...)
	mid = append(mid, heicBox("moov", heicBox("mvhd", p))...)
	mid = append(mid, heicBox("mdat", bytes.Repeat([]byte{0x55}, 3<<20))...)
	if got, ok := readVideoDate(write("mid.mp4", mid)); ok {
		t.Errorf("moov 在中部且越出双窗时应降级返回 false, got (%v, true)", got)
	}
}

// TestReadEXIFDateBareTIFF .tif/.tiff 在 exifDateExts 中但解析器曾只认 JPEG/HEIC，TIFF 的 EXIF 永远不生效
// （用户审查 [85]）：parseEXIFBytes 须把裸 TIFF 流（II*/MM* 头）整段直接交 parseTIFFEXIFDate。
// 覆盖小头/大头两种字节序、只含 IFD0 DateTime 无 SubIFD 的回落、魔数错误（43）拒绝。
func TestReadEXIFDateBareTIFF(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
		return p
	}
	want := time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)
	// 小头 .tif：SubIFD DateTimeOriginal 优先
	if got, ok := readEXIFDate(write("le.tif", buildTIFF(binary.LittleEndian, "2026:01:01 00:00:00", "2026:05:20 10:00:00"))); !ok || !got.Equal(want) {
		t.Errorf("小头 .tif = (%v, %v), want (%v, true)（DateTimeOriginal 优先于 DateTime）", got, ok, want)
	}
	// 大头 .tiff：仅 IFD0 DateTime（无 SubIFD）回落
	if got, ok := readEXIFDate(write("be.tiff", buildTIFF(binary.BigEndian, "2026:05:20 10:00:00", ""))); !ok || !got.Equal(want) {
		t.Errorf("大头 .tiff = (%v, %v), want (%v, true)（无 SubIFD 时回落 DateTime）", got, ok, want)
	}
	// 魔数 42 错（43）：按损坏拒绝，不误读
	bad := buildTIFF(binary.LittleEndian, "2026:05:20 10:00:00", "")
	bad[2] = 0x2B
	if got, ok := readEXIFDate(write("bad.tif", bad)); ok {
		t.Errorf("魔数 43 的伪 TIFF 应返回 false, got (%v, true)", got)
	}
}

// buildTIFFWithMeta 构造带机型标签的最小 TIFF 载荷：IFD0 依次含 Make/Model/DateTime（对应入参非空时
// 写入，字符串值均 >4 字节走偏移存储）与 Exif SubIFD 指针，SubIFD 含 DateTimeOriginal。供 readEXIFMetaNote 测试。
func buildTIFFWithMeta(order binary.ByteOrder, mk, mdl, dt, orig string) []byte {
	type tiffEntry struct {
		tag uint16
		str string // ASCII 条目的值
		ptr bool   // true 为 SubIFD 指针条目
	}
	var entries []tiffEntry
	if mk != "" {
		entries = append(entries, tiffEntry{tag: exifTagMake, str: mk})
	}
	if mdl != "" {
		entries = append(entries, tiffEntry{tag: exifTagModel, str: mdl})
	}
	if dt != "" {
		entries = append(entries, tiffEntry{tag: exifTagDateTime, str: dt})
	}
	if orig != "" {
		entries = append(entries, tiffEntry{tag: exifTagExifIFDPointer, ptr: true})
	}
	ifd0Off := 8
	ifd0Size := 2 + 12*len(entries) + 4
	strOff := ifd0Off + ifd0Size
	valOffs := make(map[uint16]int)
	for _, e := range entries {
		if !e.ptr {
			valOffs[e.tag] = strOff
			strOff += len(e.str) + 1
		}
	}
	subOff := strOff
	origValOff := subOff + 2 + 12 + 4
	total := origValOff
	if orig != "" {
		total += len(orig) + 1
	}
	b := make([]byte, total)
	if order == binary.LittleEndian {
		copy(b[0:4], "II\x2a\x00")
	} else {
		copy(b[0:4], "MM\x00\x2a")
	}
	order.PutUint32(b[4:8], uint32(ifd0Off))
	order.PutUint16(b[ifd0Off:ifd0Off+2], uint16(len(entries)))
	for i, e := range entries {
		en := ifd0Off + 2 + i*12
		order.PutUint16(b[en:en+2], e.tag)
		order.PutUint16(b[en+2:en+4], 2)
		order.PutUint32(b[en+4:en+8], uint32(len(e.str)+1))
		if e.ptr {
			order.PutUint16(b[en+2:en+4], 4)
			order.PutUint32(b[en+4:en+8], 1)
			order.PutUint32(b[en+8:en+12], uint32(subOff))
		} else {
			order.PutUint32(b[en+8:en+12], uint32(valOffs[e.tag]))
			copy(b[valOffs[e.tag]:valOffs[e.tag]+len(e.str)+1], e.str+"\x00")
		}
	}
	order.PutUint32(b[ifd0Off+ifd0Size-4:ifd0Off+ifd0Size], 0) // 下一 IFD 指针置零
	if orig != "" {
		order.PutUint16(b[subOff:subOff+2], 1)
		order.PutUint16(b[subOff+2:subOff+4], exifTagDateTimeOriginal)
		order.PutUint16(b[subOff+4:subOff+6], 2)
		order.PutUint32(b[subOff+6:subOff+10], uint32(len(orig)+1))
		order.PutUint32(b[subOff+10:subOff+14], uint32(origValOff))
		order.PutUint32(b[subOff+14:subOff+18], 0)
		copy(b[origValOff:origValOff+len(orig)+1], orig+"\x00")
	}
	return b
}

// TestReadEXIFMetaNote 预览抽样的机型+拍摄时刻备注：机型+时刻齐全拼 "Make Model HH:MM"、
// SubIFD DateTimeOriginal 优先覆盖 IFD0 DateTime、无机型只给时刻、无时刻只给机型、
// 损坏载荷返回空串（前端不展示）、JPEG 文件路径经 locateEXIFTIFF 集成取值。
func TestReadEXIFMetaNote(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("写入测试文件失败: %v", err)
		}
		return p
	}
	// 机型+时刻齐全，且 SubIFD Original(03:57) 覆盖 IFD0 DateTime(00:00)——与归档信号同源
	full := buildTIFFWithMeta(binary.LittleEndian, "NIKON CORPORATION", "NIKON D5200", "2026:01:01 00:00:00", "2013:04:01 03:57:00")
	if got := parseTIFFMakeModelMoment(full); got != "NIKON CORPORATION NIKON D5200 03:57" {
		t.Errorf("机型+时刻备注 = %q, want %q（Original 优先）", got, "NIKON CORPORATION NIKON D5200 03:57")
	}
	// 大头序：无机型仅 IFD0 DateTime 回落
	if got := parseTIFFMakeModelMoment(buildTIFFWithMeta(binary.BigEndian, "", "", "2026:05:20 10:00:00", "")); got != "10:00" {
		t.Errorf("无机型备注 = %q, want \"10:00\"", got)
	}
	// 无时刻仅机型
	if got := parseTIFFMakeModelMoment(buildTIFFWithMeta(binary.LittleEndian, "Canon", "EOS 700D", "", "")); got != "Canon EOS 700D" {
		t.Errorf("无时刻备注 = %q, want \"Canon EOS 700D\"", got)
	}
	// Original 为全零脏值、DateTime 有效：备注须回落 DateTime 时刻（与归档信号同拒绝脏值），
	// 不得显示脏值里的 "00:00"——否则备注恰制造出它想帮用户发现的错误时钟信号
	if got := parseTIFFMakeModelMoment(buildTIFFWithMeta(binary.LittleEndian, "Canon", "EOS 700D", "2026:05:20 10:00:00", "0000:00:00 00:00:00")); got != "Canon EOS 700D 10:00" {
		t.Errorf("Original 脏值备注 = %q, want \"Canon EOS 700D 10:00\"（回落 DateTime）", got)
	}
	// Original 与 DateTime 均为 1970 脏值：无有效时刻可展示，只给机型
	if got := parseTIFFMakeModelMoment(buildTIFFWithMeta(binary.LittleEndian, "Canon", "EOS 700D", "1970:01:01 08:00:00", "1970:01:01 00:00:00")); got != "Canon EOS 700D" {
		t.Errorf("双脏值备注 = %q, want \"Canon EOS 700D\"（时刻全无效则不展示）", got)
	}
	// 魔数错误：按损坏返回空串
	bad := buildTIFFWithMeta(binary.LittleEndian, "Canon", "EOS 700D", "2026:05:20 10:00:00", "")
	bad[2] = 0x2B
	if got := parseTIFFMakeModelMoment(bad); got != "" {
		t.Errorf("损坏载荷备注 = %q, want 空串", got)
	}
	// 文件路径集成：JPEG 容器经 locateEXIFTIFF 后解析出同样结果
	if got := readEXIFMetaNote(write("cam.jpg", wrapJPEG(full))); got != "NIKON CORPORATION NIKON D5200 03:57" {
		t.Errorf("JPEG 路径备注 = %q, want %q", got, "NIKON CORPORATION NIKON D5200 03:57")
	}
	// 不存在的文件：返回空串不报错
	if got := readEXIFMetaNote(filepath.Join(dir, "gone.jpg")); got != "" {
		t.Errorf("缺失文件备注 = %q, want 空串", got)
	}
}
