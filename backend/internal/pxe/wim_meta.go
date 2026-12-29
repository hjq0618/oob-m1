package pxe

// wim_meta.go —— 从 install.wim / boot.wim 的 XML 元数据取「目标系统 build」。
//
// 复用 wimvol.go 的 readWIMXMLResource（只读文件头 + 那段 XML，不加载镜像本体），
// 本文件只补两件 wimvol 不关心的事：<VERSION>（10.0.<BUILD>）与 <DISPLAYNAME>。
//
// 口径：
//   - 这是「目标系统版本」的唯一机器事实源，人工登记的 os_version 只作兜底文案；
//   - 解析失败一律返回 error，由调用方退化到文件名推测并显式标出来源，
//     绝不允许猜出来的值冒充 wim-xml 检测结果。

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

// ErrWIMNoMeta 表示文件头合法但取不到可用 XML 元数据。
var ErrWIMNoMeta = errors.New("pxe: wim meta unavailable")

// WimMeta 是检测结果里真正要用的字段。
type WimMeta struct {
	ImageCount  int
	Major       int
	Minor       int
	Build       int
	DisplayName string // 如 Windows Server 2019 SERVERSTANDARD
	Name        string // 如 Windows Server 2019 SERVERSTANDARD
	EditionID   string // 如 ServerStandard
	Arch        string // WIM XML 带 <ARCH> 时才填
}

// ReadWimMeta 读取 wim/esd 的元数据（第一卷）。
// 标准 install.wim 的多卷共用同一个 build，取第一卷即可，不必挑 edition。
func ReadWimMeta(path string) (WimMeta, error) {
	data := readWIMXMLResource(path)
	if data == nil {
		return WimMeta{}, ErrWIMNoMeta
	}
	return parseWIMMetaXML(data)
}

// parseWIMMetaXML 解析一段 WIM 元数据 XML，抽取第一卷的版本与展示名。
func parseWIMMetaXML(data []byte) (WimMeta, error) {
	text := strings.TrimSpace(decodeWIMText(data))
	if !strings.Contains(text, "<WIM") {
		return WimMeta{}, ErrWIMNoMeta
	}
	var doc wimXMLDoc
	if err := xml.Unmarshal([]byte(text), &doc); err != nil {
		return WimMeta{}, fmt.Errorf("parse wim xml: %w", err)
	}
	if len(doc.Images) == 0 {
		return WimMeta{}, ErrWIMNoMeta
	}
	img := doc.Images[0]
	m := WimMeta{
		ImageCount:  len(doc.Images),
		Major:       img.Windows.Version.Major,
		Minor:       img.Windows.Version.Minor,
		Build:       img.Windows.Version.Build,
		DisplayName: strings.TrimSpace(img.Windows.DisplayName),
		Name:        strings.TrimSpace(img.Name),
		EditionID:   strings.TrimSpace(img.Windows.EditionID),
		Arch:        strings.TrimSpace(img.Windows.Arch),
	}
	// 微软官方 install.wim 没有 <DISPLAYNAME>，展示名回退到 <NAME>。
	if m.DisplayName == "" {
		m.DisplayName = m.Name
	}
	if m.Build <= 0 {
		return WimMeta{}, ErrWIMNoMeta
	}
	return m, nil
}
