package main

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// literalPatterns 字面时间模式表：每个模式整体锚定文件名主干（去扩展名），
// 前缀为可选的字母/中文段，6 个命名捕获组统一按 年(y)-月(mo)-日(d)-时(h)-分(mi)-秒(s) 顺序抽取。
var literalPatterns = []*regexp.Regexp{
	// 紧凑 14 位连续数字：微信图片_20261105083147、20261105083147
	regexp.MustCompile(`^[\p{Han}A-Za-z]*_?(?P<y>\d{4})(?P<mo>\d{2})(?P<d>\d{2})(?P<h>\d{2})(?P<mi>\d{2})(?P<s>\d{2})$`),
	// 8 位日期 + 单个分隔符 + 6 位时间：IMG_20261105_083147、20211105-083147
	regexp.MustCompile(`^(?:[A-Za-z]+_)?(?P<y>\d{4})(?P<mo>\d{2})(?P<d>\d{2})[-_](?P<h>\d{2})(?P<mi>\d{2})(?P<s>\d{2})$`),
	// 全下划线 6 段：VID_2026_11_05_08_31_47、2021_11_05_20_31_47
	regexp.MustCompile(`^(?:[A-Za-z]+_)?(?P<y>\d{4})_(?P<mo>\d{2})_(?P<d>\d{2})_(?P<h>\d{2})_(?P<mi>\d{2})_(?P<s>\d{2})$`),
	// 全短横线 6 段：Screenshot_2026-11-05-08-31-47
	regexp.MustCompile(`^(?:[A-Za-z]+_)?(?P<y>\d{4})-(?P<mo>\d{2})-(?P<d>\d{2})-(?P<h>\d{2})-(?P<mi>\d{2})-(?P<s>\d{2})$`),
}

// msTimestampPattern 毫秒时间戳：主干恰为 13 位数字、或字母前缀 + 13 位数字（如 mmexport1636086706593）；14 位及以上不命中。
var msTimestampPattern = regexp.MustCompile(`^[A-Za-z]*(?P<ms>\d{13})$`)

// validDateSeg 校验 8 位数字日期段是否为真实存在的日期：年份 1900–2099、月 01–12、日 01–31，
// 再用 time.Date 构造后回验 Month/Day 一致以拒绝 02-30 这类溢出值，防止订单号/编号被误判为日期。
func validDateSeg(y, m, d int) bool {
	if y < 1900 || y > 2099 || m < 1 || m > 12 || d < 1 || d > 31 {
		return false
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	return t.Year() == y && int(t.Month()) == m && t.Day() == d
}

// parseFilenameDate 从文件名（含扩展名）中解析拍摄时间。
// 毫秒时间戳类（纯 13 位数字、字母前缀 + 13 位数字）按 time.Local 换算；
// 字面类（IMG_20261105_083147 等）直接以文件名中的数字 time.Date 构造，不做时区换算（时区参数仅作占位）。
// 日期段须过 validDateSeg 校验；无匹配返回 false。
func parseFilenameDate(name string) (time.Time, bool) {
	stem := name
	if i := strings.LastIndex(name, "."); i > 0 {
		stem = name[:i]
	}
	if m := msTimestampPattern.FindStringSubmatch(stem); m != nil {
		ms, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return time.Time{}, false
		}
		return time.UnixMilli(ms).Local(), true
	}
	for _, re := range literalPatterns {
		m := re.FindStringSubmatch(stem)
		if m == nil {
			continue
		}
		y, errY := strconv.Atoi(m[re.SubexpIndex("y")])
		mo, errMo := strconv.Atoi(m[re.SubexpIndex("mo")])
		d, errD := strconv.Atoi(m[re.SubexpIndex("d")])
		h, errH := strconv.Atoi(m[re.SubexpIndex("h")])
		mi, errMi := strconv.Atoi(m[re.SubexpIndex("mi")])
		s, errS := strconv.Atoi(m[re.SubexpIndex("s")])
		if errY != nil || errMo != nil || errD != nil || errH != nil || errMi != nil || errS != nil || !validDateSeg(y, mo, d) {
			return time.Time{}, false
		}
		// 时分秒范围校验：越界（如 25 时、61 分）会被 time.Date 规范化进位到次日/下一分，须先行拒绝
		if h < 0 || h > 23 || mi < 0 || mi > 59 || s < 0 || s > 59 {
			return time.Time{}, false
		}
		return time.Date(y, time.Month(mo), d, h, mi, s, 0, time.UTC), true
	}
	return time.Time{}, false
}

// dirDatePatterns 目录名日期模式表：完整日期在前、年月在后（保证 20260512 类名优先按完整日期解析），
// 每种格式允许紧跟非数字开头的任意后缀（如「20260512备份」「2026-05-12 出游」）——数字开头的后缀会制造
// 订单号歧义（2026051 会被读作 2026-05 + "1"），故一律拒绝；纯年（2026）无对应模式、天然不命中。
var dirDatePatterns = []*regexp.Regexp{
	// 紧凑完整日期 + 非数字开头后缀：20260512、20260512备份
	regexp.MustCompile(`^(?P<y>\d{4})(?P<mo>\d{2})(?P<d>\d{2})(?P<suffix>[^\d].*)?$`),
	// 短横线完整日期 + 非数字开头后缀：2026-05-12、2026-05-12 出游
	regexp.MustCompile(`^(?P<y>\d{4})-(?P<mo>\d{2})-(?P<d>\d{2})(?P<suffix>[^\d].*)?$`),
	// 紧凑年月 + 非数字开头后缀：202605
	regexp.MustCompile(`^(?P<y>\d{4})(?P<mo>\d{2})(?P<suffix>[^\d].*)?$`),
	// 短横线年月 + 非数字开头后缀：2026-05
	regexp.MustCompile(`^(?P<y>\d{4})-(?P<mo>\d{2})(?P<suffix>[^\d].*)?$`),
}

// parseDirDate 从目录名中解析归档日期。
// 只认精确格式 20260512 / 202605 / 2026-05-12 / 2026-05（后缀禁止以数字开头，见模式表注释）；年月格式取该月 1 日；
// 纯年（粒度太粗）与「2019国庆」类模糊名不认；日期段须过 validDateSeg（年份 1900–2099）校验以拒订单号类目录名。
func parseDirDate(name string) (time.Time, bool) {
	for _, re := range dirDatePatterns {
		m := re.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		y, errY := strconv.Atoi(m[re.SubexpIndex("y")])
		mo, errMo := strconv.Atoi(m[re.SubexpIndex("mo")])
		if errY != nil || errMo != nil {
			return time.Time{}, false
		}
		// 完整日期模式解析日字段；年月模式无 d 捕获组（SubexpIndex 返回 -1），取该月 1 日
		d := 1
		if di := re.SubexpIndex("d"); di >= 0 && m[di] != "" {
			v, err := strconv.Atoi(m[di])
			if err != nil {
				return time.Time{}, false
			}
			d = v
		}
		if !validDateSeg(y, mo, d) {
			return time.Time{}, false
		}
		return time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC), true
	}
	return time.Time{}, false
}

// ---- EXIF 日期读取（JPEG/HEIC）----

const (
	exifTagDateTime         = 0x0132 // DateTime：IFD0 内的文件修改时间
	exifTagExifIFDPointer   = 0x8769 // Exif SubIFD 指针（LONG，值字段即 SubIFD 相对 TIFF 头的偏移）
	exifTagDateTimeOriginal = 0x9003 // DateTimeOriginal：实际拍摄时间（Exif SubIFD 内）
)

// exifTimeLayout EXIF 时间字符串格式，按字面解析、不做时区换算
const exifTimeLayout = "2006:01:02 15:04:05"

// ---- 有界 IO 窗口：元数据只读文件头/尾几 MB，绝不整文件读入（性能承诺） ----

// exifHeadLimit EXIF 头窗大小：JPEG APP 段与 HEIC 的 meta/iloc 均位于文件头部，1MB 足够覆盖。
const exifHeadLimit = 1 << 20

// exifFullReadLimit EXIF 头窗定位失败时的回退全量读上限：仅当文件本身 ≤64MB 才回退（HEIC 的 Exif item
// 可能藏在头窗之外的 mdat 里，小文件全量读一次兜底不丢正确性）；更大的文件直接放弃本信号沿链降级，
// 防 GB 级 HEIC 回退炸弹。var 而非 const：测试注入缩小上限以覆盖降级分支。
var exifFullReadLimit = int64(64 << 20)

// 视频头/尾窗大小：faststart 布局 moov 紧随 ftyp 在头部；moov-at-end 布局 moov 是最后一个 box 在尾部。
const (
	videoHeadWindow = 2 << 20
	videoTailWindow = 2 << 20
)

// readHeadWindow 读已打开文件头部最多 limit 字节（文件更小则全量），返回实际读到的字节与 Stat 得到的
// 文件总大小；读取期间文件被并发截断时返回已读部分（截断窗口交由各解析器按损坏降级）。Stat/读失败返回错误。
func readHeadWindow(f *os.File, limit int64) ([]byte, int64, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	n := limit
	if st.Size() < n {
		n = st.Size()
	}
	buf := make([]byte, n)
	rn, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, 0, err
	}
	return buf[:rn], st.Size(), nil
}

// readEXIFDate 从 JPEG/HEIC 文件读取 EXIF 拍摄时间：优先 DateTimeOriginal(0x9003)，回落 DateTime(0x0132)。
// 时间按 "2006:01:02 15:04:05" 字面解析；脏值白名单（全零占位、1970/1904 epoch）判无效，沿信号链降级，
// 绝不归出 KK197001/KK190401；文件头不是 JPEG/HEIC 或读取失败一律返回 (零值, false)，不返回 error。
// IO 策略（不整文件读入）：先只读头 1MB 窗口解析（JPEG APP 段、HEIC meta/iloc 均在头部）；
// 定位不到载荷且文件比窗口大时，≤64MB 的小文件回退一次全量读兜底，超过则放弃本信号降级。
func readEXIFDate(path string) (time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	head, size, err := readHeadWindow(f, exifHeadLimit)
	_ = f.Close()
	if err != nil {
		return time.Time{}, false
	}
	if t, ok := parseEXIFBytes(head); ok {
		return t, true
	}
	if size > int64(len(head)) && size <= exifFullReadLimit {
		if full, ferr := os.ReadFile(path); ferr == nil {
			return parseEXIFBytes(full)
		}
	}
	return time.Time{}, false
}

// parseEXIFBytes 在给定字节窗口内定位 JPEG/HEIC 的 EXIF TIFF 载荷，或识别裸 TIFF 流（.tif/.tiff 文件本体
// 即此形态），并解析拍摄时间；窗口可以是头部截断窗口（各定位解析器对越界一律按损坏返回 nil，截断行为
// 与全量解析一致，不会误读半截数据）。
func parseEXIFBytes(data []byte) (time.Time, bool) {
	tiff := locateEXIFTIFF(data)
	if tiff == nil {
		return time.Time{}, false
	}
	return parseTIFFEXIFDate(tiff)
}

// locateEXIFTIFF 在给定字节窗口内定位 EXIF TIFF 载荷：JPEG 的 APP1 段、HEIC 的 Exif item，
// 或裸 TIFF 流（.tif/.tiff 文件本体即此形态，整段窗口直接返回）；定位不到返回 nil。
func locateEXIFTIFF(data []byte) []byte {
	switch {
	case len(data) >= 2 && data[0] == 0xFF && data[1] == 0xD8:
		return jpegEXIFTIFF(data)
	case isHEICFTYP(data):
		return heicEXIFTIFF(data)
	case isBareTIFF(data):
		return data
	default:
		return nil
	}
}

// isBareTIFF 判定裸 TIFF 流：字节序标记 II/MM + 魔数 42（小头/大头各按自身序读）。
// .tif/.tiff 文件以此开头，与 JPEG(FFD8)/HEIC(ftyp) 头无歧义。
func isBareTIFF(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	switch string(data[0:2]) {
	case "II":
		return binary.LittleEndian.Uint16(data[2:4]) == 0x2A
	case "MM":
		return binary.BigEndian.Uint16(data[2:4]) == 0x2A
	}
	return false
}

// parseEXIFTimestamp 校验并字面解析单个 EXIF 时间字符串：先去尾部 NUL/空白，
// 三类脏值（全零占位、1970:01:01*、1904:01:01*）精确命中即判无效，其余交 time.Parse 校验日期真实性。
func parseEXIFTimestamp(s string) (time.Time, bool) {
	s = strings.TrimRight(s, "\x00 \t")
	if s == "" || s == "0000:00:00 00:00:00" || strings.HasPrefix(s, "1970:01:01") || strings.HasPrefix(s, "1904:01:01") {
		return time.Time{}, false
	}
	t, err := time.Parse(exifTimeLayout, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// jpegEXIFTIFF 遍历 JPEG 段定位 APP1(0xE1) 中 "Exif\0\0" 头后的 TIFF 载荷。
// 遇 SOS/EOI 即止（EXIF 段必在其前）；段长越界或结构损坏返回 nil。
func jpegEXIFTIFF(data []byte) []byte {
	p := 2
	for p+4 <= len(data) {
		if data[p] != 0xFF {
			return nil
		}
		marker := data[p+1]
		if marker == 0xFF { // 填充字节
			p++
			continue
		}
		if marker == 0xD9 || marker == 0xDA { // EOI / SOS：之后不会再有 EXIF
			return nil
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) { // 无载荷独立标记
			p += 2
			continue
		}
		segLen := int(data[p+2])<<8 | int(data[p+3])
		if segLen < 2 || p+2+segLen > len(data) {
			return nil
		}
		if marker == 0xE1 && segLen >= 8 && string(data[p+4:p+10]) == "Exif\x00\x00" {
			return data[p+10 : p+2+segLen]
		}
		p += 2 + segLen
	}
	return nil
}

// parseTIFFEXIFDate 解析 TIFF 载荷：认小头(II)/大头(MM)字节序与魔数 42，
// 遍历 IFD0 取 DateTime(0x0132) 与 Exif SubIFD 指针(0x8769)，再进 SubIFD 取 DateTimeOriginal(0x9003)；
// 优先 Original，回落 DateTime；只认这两个 tag，其余条目一律跳过。
func parseTIFFEXIFDate(tiff []byte) (time.Time, bool) {
	if len(tiff) < 8 {
		return time.Time{}, false
	}
	var order binary.ByteOrder
	switch string(tiff[0:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return time.Time{}, false
	}
	if order.Uint16(tiff[2:4]) != 0x2A {
		return time.Time{}, false
	}
	var dateTime string
	hasDateTime := false
	subIFD := -1
	forEachIFDEntry(tiff, order, int(order.Uint32(tiff[4:8])), func(tag, typ uint16, count uint32, valOff int) {
		switch tag {
		case exifTagDateTime:
			if typ == 2 {
				if s, ok := ifdASCIIValue(tiff, order, count, valOff); ok {
					dateTime, hasDateTime = s, true
				}
			}
		case exifTagExifIFDPointer:
			if typ == 4 && count == 1 && valOff+4 <= len(tiff) {
				subIFD = int(order.Uint32(tiff[valOff : valOff+4]))
			}
		}
	})
	if subIFD >= 0 {
		var orig string
		hasOrig := false
		forEachIFDEntry(tiff, order, subIFD, func(tag, typ uint16, count uint32, valOff int) {
			if tag == exifTagDateTimeOriginal && typ == 2 {
				if s, ok := ifdASCIIValue(tiff, order, count, valOff); ok {
					orig, hasOrig = s, true
				}
			}
		})
		if hasOrig {
			if t, ok := parseEXIFTimestamp(orig); ok {
				return t, true
			}
		}
	}
	if hasDateTime {
		return parseEXIFTimestamp(dateTime)
	}
	return time.Time{}, false
}

// 预览抽样的机型标签（IFD0 内 ASCII 条目）：与拍摄时间同窗读取，供人工核对相机时钟漂移。
const (
	exifTagMake  = 0x010F // Make：相机制造商（如 NIKON CORPORATION）
	exifTagModel = 0x0110 // Model：相机型号（如 NIKON D5200）
)

// readEXIFMetaNote 读照片 EXIF 的机型与拍摄时刻，拼成预览抽样行用的备注 "Canon EOS 700D 03:57"。
// 用途：相机时钟漂移（两机同场景拍摄、EXIF 却相差数月）程序无法自动判定真值，把机型+时刻摆到
// 预览抽样里让用户人工核对（凌晨 03:57、双机时间矛盾等异常一眼可见）。
// 时刻取 DateTimeOriginal 优先、DateTime 回落（经 parseEXIFTimestamp 同拒绝全零/1970/1904 脏值，
// 保证展示与实际归类依据一致），只取 "HH:MM"——年月日由目标目录名表达；机型缺失则只给时刻，全缺返回空串（前端不展示）。
// 仅在预览聚合的抽样项上调用（每目录≤5 条），读文件头 1MB 窗口，IO 增量可控。
func readEXIFMetaNote(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	head, _, err := readHeadWindow(f, exifHeadLimit)
	_ = f.Close()
	if err != nil {
		return ""
	}
	tiff := locateEXIFTIFF(head)
	if tiff == nil {
		return ""
	}
	return parseTIFFMakeModelMoment(tiff)
}

// parseTIFFMakeModelMoment 从 TIFF 载荷解析机型与拍摄时刻备注：IFD0 取 Make/Model 与拍摄时间
//（Original 优先回落 DateTime，与 parseTIFFEXIFDate 同语义），返回 "Make Model HH:MM" 形态；
// 结构损坏或字段全缺返回空串，绝不返回错误（备注属锦上添花，失败即不展示）。
func parseTIFFMakeModelMoment(tiff []byte) string {
	if len(tiff) < 8 {
		return ""
	}
	var order binary.ByteOrder
	switch string(tiff[0:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return ""
	}
	if order.Uint16(tiff[2:4]) != 0x2A {
		return ""
	}
	var make, model, moment string
	subIFD := -1
	forEachIFDEntry(tiff, order, int(order.Uint32(tiff[4:8])), func(tag, typ uint16, count uint32, valOff int) {
		if typ != 2 {
			if tag == exifTagExifIFDPointer && typ == 4 && count == 1 && valOff+4 <= len(tiff) {
				subIFD = int(order.Uint32(tiff[valOff : valOff+4]))
			}
			return
		}
		s, ok := ifdASCIIValue(tiff, order, count, valOff)
		if !ok {
			return
		}
		switch tag {
		case exifTagMake:
			make = strings.TrimSpace(s)
		case exifTagModel:
			model = strings.TrimSpace(s)
		case exifTagDateTime:
			if moment == "" {
				if t, ok := parseEXIFTimestamp(s); ok {
					moment = t.Format("15:04")
				}
			}
		}
	})
	if subIFD >= 0 {
		forEachIFDEntry(tiff, order, subIFD, func(tag, typ uint16, count uint32, valOff int) {
			if tag == exifTagDateTimeOriginal && typ == 2 {
				if s, ok := ifdASCIIValue(tiff, order, count, valOff); ok {
					if t, ok := parseEXIFTimestamp(s); ok {
						moment = t.Format("15:04") // Original 优先于 IFD0 的 DateTime（脏值同样拒绝并回落）
					}
				}
			}
		})
	}
	device := strings.TrimSpace(make + " " + model)
	if device == "" {
		return moment
	}
	if moment == "" {
		return device
	}
	return device + " " + moment
}

// forEachIFDEntry 按字节序遍历一个 IFD 的 12 字节条目并回调（tag、type、count、值字段偏移），
// 条目数超出数据范围视为损坏直接不回调；返回是否成功走完整个 IFD。
func forEachIFDEntry(tiff []byte, order binary.ByteOrder, ifdOff int, fn func(tag, typ uint16, count uint32, valOff int)) bool {
	if ifdOff < 0 || ifdOff+2 > len(tiff) {
		return false
	}
	n := int(order.Uint16(tiff[ifdOff : ifdOff+2]))
	if n > (len(tiff)-ifdOff-2)/12 {
		return false
	}
	for i := 0; i < n; i++ {
		e := ifdOff + 2 + i*12
		fn(order.Uint16(tiff[e:e+2]), order.Uint16(tiff[e+2:e+4]), order.Uint32(tiff[e+4:e+8]), e+8)
	}
	return true
}

// ifdASCIIValue 读取 ASCII(type 2) 条目的字符串值（去尾部 NUL）：count<=4 内联在值字段，否则值字段存相对
// TIFF 头的偏移；越界（截断文件、超长 count）一律返回 false。
func ifdASCIIValue(tiff []byte, order binary.ByteOrder, count uint32, valOff int) (string, bool) {
	if count == 0 || valOff+4 > len(tiff) {
		return "", false
	}
	start := valOff
	if count > 4 {
		start = int(order.Uint32(tiff[valOff : valOff+4]))
	}
	if start < 0 || start > len(tiff) || int64(start)+int64(count) > int64(len(tiff)) {
		return "", false
	}
	return strings.TrimRight(string(tiff[start:start+int(count)]), "\x00"), true
}

// isHEICFTYP 判断 ISO BMFF 文件头是否 HEIC 家族：major/compatible brand 前缀为 hei 或等于 mif1/msf1，
// 以排除同容器的 mp4/mov 误判。
func isHEICFTYP(data []byte) bool {
	if len(data) < 16 || string(data[4:8]) != "ftyp" {
		return false
	}
	end := int(binary.BigEndian.Uint32(data[0:4]))
	if end < 16 || end > len(data) {
		return false // ftyp 至少 16 字节（头 8 + major 4 + minor 4），尺寸异常视为损坏
	}
	for off := 8; off+4 <= end; off += 4 {
		brand := string(data[off : off+4])
		if strings.HasPrefix(brand, "hei") || brand == "mif1" || brand == "msf1" {
			return true
		}
	}
	return false
}

// ---- 视频元数据日期读取（mp4/mov mvhd）----

// mp4EpochSecs mvhd creation_time 的基准 1904-01-01 00:00:00 UTC 相对 Unix epoch 的秒差。
const mp4EpochSecs = 2082844800

// readVideoDate 从 mp4/mov 容器读取 mvhd 的 creation_time 拍摄时间：复用 walkBoxes 在顶层定位 moov，
// 再嵌套遍历其载荷找 mvhd（moov 是普通容器 box，子 box 直接从载荷开始）；version 0 取 32 位秒、
// version 1 取 64 位秒，一律按 1904-01-01 epoch 换算为 time.Local 使用；creation_time==0、版本未知、
// 载荷截断、结构损坏或读取失败一律返回 (零值, false)，不返回 error。
// IO 策略（GB 级视频不整文件载入，防 OOM）：先读头 2MB 窗口按 box 边界找 moov（faststart 布局）；
// 找不到再读尾 2MB 窗口（moov-at-end 布局）——尾窗起点可能落在 mdat 中间、box 边界不对齐，
// 改为在窗内扫 "moov" 签名并要求整个 moov box 完整落在窗内；moov 在文件中部或跨头尾窗边界的
// 布局按降级处理（沿信号链走 filename/dirname/mtime），绝不越界读。
func readVideoDate(path string) (time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer func() { _ = f.Close() }()
	head, size, err := readHeadWindow(f, videoHeadWindow)
	if err != nil {
		return time.Time{}, false
	}
	if t, ok := videoDateFromWindow(head, 0, len(head)); ok {
		return t, true
	}
	if size <= int64(len(head)) {
		return time.Time{}, false // 文件整体已在头窗内仍无 moov：真没有，无需尾窗
	}
	tailN := int64(videoTailWindow)
	if size < tailN {
		tailN = size
	}
	tail := make([]byte, tailN)
	rn, rerr := f.ReadAt(tail, size-tailN)
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return time.Time{}, false
	}
	tail = tail[:rn]
	for i := 4; i+4 <= len(tail); i++ {
		if string(tail[i:i+4]) != "moov" {
			continue
		}
		bsize := int(binary.BigEndian.Uint32(tail[i-4 : i]))
		boxEnd := i - 4 + bsize
		if bsize == 0 {
			boxEnd = len(tail) // size==0：box 延伸至文件末尾，即尾窗末尾
		}
		if boxEnd > len(tail) || boxEnd < i+4 { // moov 不完整（跨出头尾窗边界）或尺寸非法：降级，不越界读
			continue
		}
		if t, ok := mvhdTimeIn(tail, i+4, boxEnd); ok { // 候选 moov 载荷范围直接进内层找 mvhd
			return t, true
		}
	}
	return time.Time{}, false
}

// videoDateFromWindow 在按 box 边界对齐的窗口 [start,end) 内定位顶层 moov 并进其载荷取 mvhd 时间；
// 头窗调用（faststart 布局 moov 是顶层 box）。尾窗候选请直接调 mvhdTimeIn。
func videoDateFromWindow(data []byte, start, end int) (time.Time, bool) {
	var t time.Time
	found := false
	walkBoxes(data, start, end, func(boxType string, s, e int) bool {
		if boxType != "moov" {
			return false
		}
		if got, ok := mvhdTimeIn(data, s, e); ok {
			t, found = got, true
		}
		return found
	})
	return t, found
}

// mvhdTimeIn 在 moov 载荷范围 [s,e) 内遍历子 box 取 mvhd 的 creation_time；version 0 取 32 位秒、
// version 1 取 64 位秒，按 1904-01-01 epoch 换算为 time.Local。只认 mvhd：moov 内其他子 box
//（trak/meta 等）首字节撞上 0/1 也不得误采；载荷截断、creation_time==0 一律 (零值, false)。
func mvhdTimeIn(data []byte, s, e int) (time.Time, bool) {
	var sec uint64
	found := false
	walkBoxes(data, s, e, func(inner string, ps, pe int) bool {
		if inner != "mvhd" {
			return false
		}
		// 长度先于版本字节判断：payload 可能为空，先保证 data[ps] 不越界
		switch {
		case pe-ps >= 12 && data[ps] == 1:
			sec = binary.BigEndian.Uint64(data[ps+4 : ps+12])
		case pe-ps >= 8 && data[ps] == 0:
			sec = uint64(binary.BigEndian.Uint32(data[ps+4 : ps+8]))
		default:
			return false
		}
		found = true
		return true
	})
	if !found || sec == 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(sec)-mp4EpochSecs, 0).Local(), true
}

// bmffUInt 读大端无符号整数（0–8 字节，0 字节返回 0）
func bmffUInt(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

// walkBoxes 在 [start,end) 内按 ISO BMFF 规则遍历 box：size==1 取 16 字节头的 64 位 largesize，
// size==0 延伸至 end；回调返回 true 即停止并整体返回 true；尺寸越界返回 false。
func walkBoxes(data []byte, start, end int, fn func(boxType string, payloadStart, payloadEnd int) bool) bool {
	for p := start; p+8 <= end; {
		size := int(binary.BigEndian.Uint32(data[p : p+4]))
		hdr := 8
		if size == 0 {
			size = end - p
		} else if size == 1 {
			if p+16 > end {
				return false
			}
			v := binary.BigEndian.Uint64(data[p+8 : p+16])
			if v > uint64(end-p) {
				return false
			}
			size, hdr = int(v), 16
		}
		if size < hdr || p+size > end {
			return false
		}
		if fn(string(data[p+4:p+8]), p+hdr, p+size) {
			return true
		}
		p += size
	}
	return false
}

// heicEXIFTIFF 定位 HEIC 中 Exif item 的 TIFF 载荷：顶层遍历找 meta，meta 内 iinf 找 item_type 为
// "Exif" 的 item ID，再由 iloc 取该 item 的绝对偏移与长度；仅支持 construction_method=0（文件绝对偏移）。
func heicEXIFTIFF(data []byte) []byte {
	metaStart, metaEnd := -1, -1
	walkBoxes(data, 0, len(data), func(t string, s, e int) bool {
		if t == "meta" {
			metaStart, metaEnd = s, e
			return true
		}
		return false
	})
	if metaStart < 0 {
		return nil
	}
	// meta 是 FullBox，子 box 从 4 字节 version/flags 之后开始
	itemID := iinfExifItemID(data, metaStart+4, metaEnd)
	if itemID < 0 {
		return nil
	}
	return ilocItemExtent(data, metaStart+4, metaEnd, itemID)
}

// iinfExifItemID 在 meta 子 box 范围内解析 iinf，返回 item_type 为 "Exif" 的 item ID，找不到返回 -1。
// 仅认 infe version 2/3（带显式 item_type）；version 0/1 是旧隐式 mime 格式，HEIC 不会使用。
func iinfExifItemID(data []byte, start, end int) int {
	itemID := -1
	walkBoxes(data, start, end, func(t string, s, e int) bool {
		if t != "iinf" || e-s < 6 {
			return false
		}
		entries := s + 6 // iinf 亦为 FullBox：version 0 条目数为 u16
		if data[s] >= 1 {
			entries = s + 8 // version 1/2 条目数为 u32
		}
		walkBoxes(data, entries, e, func(it string, ps, pe int) bool {
			if it != "infe" || pe-ps < 12 {
				return false
			}
			switch data[ps] {
			case 2: // item_ID u16 + protection u16 + item_type
				if string(data[ps+8:ps+12]) == "Exif" {
					itemID = int(binary.BigEndian.Uint16(data[ps+4 : ps+6]))
				}
			case 3: // item_ID u32 + protection u16 + item_type
				if pe-ps >= 14 && string(data[ps+10:ps+14]) == "Exif" {
					itemID = int(binary.BigEndian.Uint32(data[ps+4 : ps+8]))
				}
			}
			return itemID >= 0
		})
		return itemID >= 0
	})
	return itemID
}

// ilocItemExtent 解析 meta 内 iloc，返回指定 item 的载荷切片：version 0/1/2 的变长字段全部按规格消费
// （extent_index 仅在 v1/v2 且 construction_method=1 的 item 上存在），base_offset 计入偏移，
// 仅 construction_method=0（文件绝对偏移）的项有效；解析失败或越界返回 nil。
func ilocItemExtent(data []byte, start, end int, wantItemID int) []byte {
	var found []byte
	walkBoxes(data, start, end, func(t string, s, e int) bool {
		if t != "iloc" || e-s < 8 {
			return false
		}
		ver := int(data[s])
		offsetSize := int(data[s+4] >> 4)
		lengthSize := int(data[s+4] & 0x0F)
		baseOffsetSize := int(data[s+5] >> 4)
		indexSize := 0
		if ver == 1 || ver == 2 {
			indexSize = int(data[s+5] & 0x0F)
		}
		p := s + 6
		itemCount := 0
		if ver == 2 {
			if p+4 > e {
				return false
			}
			itemCount = int(binary.BigEndian.Uint32(data[p : p+4]))
			p += 4
		} else {
			if p+2 > e {
				return false
			}
			itemCount = int(binary.BigEndian.Uint16(data[p : p+2]))
			p += 2
		}
		for i := 0; i < itemCount; i++ {
			itemID, method0 := 0, true
			if ver == 2 {
				if p+4 > e {
					return false
				}
				itemID = int(binary.BigEndian.Uint32(data[p : p+4]))
				p += 4
			} else {
				if p+2 > e {
					return false
				}
				itemID = int(binary.BigEndian.Uint16(data[p : p+2]))
				p += 2
			}
			if ver == 1 || ver == 2 {
				if p+2 > e {
					return false
				}
				// 16 位字段 = reserved(12bit) + construction_method(4bit)，方法值在低字节低 4 位
				method0 = data[p] == 0 && data[p+1]&0x0F == 0
				p += 2
			}
			p += 2 // data_reference_index
			if p+baseOffsetSize > e {
				return false
			}
			base := bmffUInt(data[p : p+baseOffsetSize])
			p += baseOffsetSize
			if p+2 > e {
				return false
			}
			extentCount := int(binary.BigEndian.Uint16(data[p : p+2]))
			p += 2
			for j := 0; j < extentCount; j++ {
				if (ver == 1 || ver == 2) && indexSize > 0 {
					p += indexSize // extent_index：按 ISO 14496-12 仅 v1/v2 且 index_size>0 时每个 extent 前有该字段（与 construction_method 无关）
				}
				if p+offsetSize > e {
					return false
				}
				off := bmffUInt(data[p : p+offsetSize])
				p += offsetSize
				if p+lengthSize > e {
					return false
				}
				length := bmffUInt(data[p : p+lengthSize])
				p += lengthSize
				if method0 && itemID == wantItemID && length > 0 {
					abs := base + off
					if abs <= uint64(len(data)) && length <= uint64(len(data))-abs {
						found = data[int(abs):int(abs+length)]
					}
				}
			}
		}
		return false
	})
	return found
}
