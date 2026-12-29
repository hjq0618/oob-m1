package pxe

import "path/filepath"

// catalogCoversFileFn 是 catalogCoversFile 的可替换句柄：Windows 上走 CryptCAT 真实实现，
// 单测里替换成假实现，避免依赖真实签名文件。
var catalogCoversFileFn = catalogCoversFile

// catalogCoverage 判断包内每个 INF 是否被任意一个 .cat 覆盖。
// determined=false 表示一次都没能完成判定（平台不支持 / cat 无法解析），调用方应降级处理，
// 不要据此判包不可用；determined=true 时 uncovered 列出真正缺成员的 INF。
func catalogCoverage(dir string, cats, infNames []string) (uncovered []string, determined bool) {
	covered := make([]bool, len(infNames))
	anyKnown := false
	for _, cat := range cats {
		catPath := filepath.Join(dir, cat)
		for i, inf := range infNames {
			if covered[i] {
				continue
			}
			ok, known := catalogCoversFileFn(catPath, filepath.Join(dir, inf))
			if !known {
				continue
			}
			anyKnown = true
			if ok {
				covered[i] = true
			}
		}
	}
	if !anyKnown {
		return nil, false
	}
	for i, inf := range infNames {
		if !covered[i] {
			uncovered = append(uncovered, inf)
		}
	}
	return uncovered, true
}
