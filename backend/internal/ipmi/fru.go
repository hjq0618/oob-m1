package ipmi

// fru.go —— FRU 信息区解析（见 IPMI 2.0 FRU 规范的 Board / Product Info Area）。
// 仅抽取厂商 / 产品名称 / 型号（部件号）/ 版本 / 序列号等，脱敏：绝不承载口令。

import "fmt"

// 区头布局（两类区相同）：version(0) + length(1，单位 8 字节) + language(2)。
// Board Info Area 在语言码后额外有 3 字节生产日期，故字段起点为 6。

var fruProductNames = []string{"厂商", "产品名称", "型号", "产品版本", "序列号", "资产标签", "FRU 文件 ID"}
var fruBoardNames = []string{"厂商", "产品名称", "序列号", "部件号", "FRU 文件 ID"}

// parseFRUProduct 解析 FRU 产品信息区。
// 字段按固定顺序出现（不靠类型码区分），首个字段起点为下标 3。
func parseFRUProduct(area []byte) (map[string]string, error) {
	if len(area) < 4 || area[0] != 0x01 {
		return nil, newErr(CodeParse)
	}
	return parseOrderedArea(area, 3, fruProductNames)
}

// parseFRUBoard 解析 FRU 板卡信息区，首个字段起点为下标 6（跳过 3 字节生产日期）。
func parseFRUBoard(area []byte) (map[string]string, error) {
	if len(area) < 6 || area[0] != 0x01 {
		return nil, newErr(CodeParse)
	}
	return parseOrderedArea(area, 6, fruBoardNames)
}

// parseOrderedArea 按「类型/长度字节 + 值」逐字段顺序回填。
// 0xC1 为区结束标记，0x00 为填充，两者都不占字段位；长度 0 的字段占位但留空。
func parseOrderedArea(area []byte, start int, names []string) (map[string]string, error) {
	fields := make(map[string]string)
	idx := 0
	for i := start; i < len(area) && idx < len(names); i++ {
		tl := area[i]
		if tl == 0xC1 || tl == 0x00 { // 区结束标记 / 填充
			if tl == 0xC1 {
				break
			}
			continue
		}
		if tl&0xC0 != 0xC0 { // 非 8-bit ASCII 字段（如二进制/6-bit），跳过
			continue
		}
		length := int(tl & 0x3F)
		if i+1+length > len(area) {
			break
		}
		if length > 0 {
			fields[names[idx]] = string(area[i+1 : i+1+length])
		}
		idx++
		i += length
	}
	if len(fields) == 0 {
		return nil, newErr(CodeParse)
	}
	return fields, nil
}

// formatFRUFields 用于日志/排错时安全格式化（不含任何口令）。
func formatFRUFields(fields map[string]string) string {
	s := ""
	for k, v := range fields {
		s += fmt.Sprintf("%s=%s;", k, v)
	}
	return s
}
