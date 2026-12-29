package web

// toast.go —— T5（Bug3 Toast 乱码）：成功/完成类 HX-Trigger 统一走 ASCII 安全 JSON。
//
// 根因：htmx 按 Latin-1 解码响应头，curl/浏览器把 UTF-8 中文字节逐字节映射成
// Latin-1 字符 → JSON.parse 后乱码。修复：把消息里的非 ASCII rune 全部转义为
// \uXXXX，响应头即纯 ASCII，Latin-1 解码无损，JSON.parse 还原出原文中文。
// 前端零改动。

import "strings"

// asciiJSONEscape 把一个字符串编码成可直接放进 JSON 字符串字面量的「纯 ASCII」内容
// （不含两侧引号）。对 "、\、控制字符、所有非 ASCII rune 做转义；非 BMP rune
// 拆成 UTF-16 代理对。ASCII 可打印字符（0x20..0x7E）原样保留。
func asciiJSONEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r >= 0x20 && r <= 0x7E:
			b.WriteRune(r)
		case r < 0x10000:
			b.WriteString(`\u`)
			writeHex4(&b, uint16(r))
		default:
			// 非 BMP：转 UTF-16 高低代理对。
			v := r - 0x10000
			hi := uint16(0xD800 + (v >> 10))
			lo := uint16(0xDC00 + (v & 0x3FF))
			b.WriteString(`\u`)
			writeHex4(&b, hi)
			b.WriteString(`\u`)
			writeHex4(&b, lo)
		}
	}
	return b.String()
}

func writeHex4(b *strings.Builder, v uint16) {
	const hex = "0123456789abcdef"
	b.WriteByte(hex[(v>>12)&0xF])
	b.WriteByte(hex[(v>>8)&0xF])
	b.WriteByte(hex[(v>>4)&0xF])
	b.WriteByte(hex[v&0xF])
}

// ToastObject 返回单个 showToast 事件的 payload 对象：{"level":"..","message":".."}。
// 纯 ASCII，供需要复合事件（如 assetSaved）的调用方拼装。
func ToastObject(level, msg string) string {
	return `{"level":"` + asciiJSONEscape(level) + `","message":"` + asciiJSONEscape(msg) + `"}`
}

// ToastTrigger 返回纯 ASCII 的 HX-Trigger 头：{"showToast":{"level":"..","message":".."}}。
func ToastTrigger(level, msg string) string {
	return `{"showToast":` + ToastObject(level, msg) + `}`
}

// ToastTriggerMulti 返回 showToast 为数组的 HX-Trigger 头（多条成功提示）。
func ToastTriggerMulti(items ...[2]string) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		parts = append(parts, ToastObject(it[0], it[1]))
	}
	return `{"showToast":[` + strings.Join(parts, ",") + `]}`
}

// ToastTriggerWithPrefix 在根对象前置额外顶层成员（如 "assetSaved":true,），
// 再拼 showToast。prefix 必须是合法的 JSON 成员片段（本仓库调用点均为固定字面量）。
func ToastTriggerWithPrefix(prefix, level, msg string) string {
	return `{` + prefix + `"showToast":` + ToastObject(level, msg) + `}`
}

// WbErrorTrigger 返回带字段级错误契约的 HX-Trigger：与 showToast 同头追加
// wbError{code,field}，供前端高亮对应表单字段（field 取表单 name）。
// 纯 ASCII，沿用 asciiJSONEscape 口径，避免 Latin-1 解码乱码。
func WbErrorTrigger(code, field string) string {
	return `{"showToast":` + ToastObject("error", Text(code)) +
		`,"wbError":{"code":"` + asciiJSONEscape(code) +
		`","field":"` + asciiJSONEscape(field) + `"}}`
}
