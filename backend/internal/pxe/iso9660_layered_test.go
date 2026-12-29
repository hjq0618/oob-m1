package pxe

// iso9660_layered_test.go —— EL8 世代「平级多仓」布局的纯函数自测。
//
// 真机依据（统信 UOS 20 server 介质，2026-11 实测）：安装树根没有 repodata/，
// 仓库拆成 BaseOS/{repodata,Packages}、AppStream/{repodata,Packages}，
// 以及包直接放在变体目录根的 kernel510/kernel419。
// 这里只覆盖 .treeinfo 解析与路径规整（不依赖真实介质的版权内容）；
// 解包落盘与 HTTP 分发由真机导入 + anaconda 安装验证。

import (
	"testing"
)

// uosTreeInfo 是 UOS 20 介质 .treeinfo 的真实片段（[variant-*] 段逐字保留）。
const uosTreeInfo = `[general]
arch = x86_64
family = UnionTechOS
name = UnionTechOS 20
packagedir = AppStream/Packages
repository = AppStream
variant = AppStream
variants = AppStream,kernel510,kernel419,BaseOS
version = 20

[variant-AppStream]
id = AppStream
name = AppStream
packages = AppStream/Packages
repository = AppStream
type = variant

[variant-BaseOS]
id = BaseOS
name = BaseOS
packages = BaseOS/Packages
repository = BaseOS
type = variant

[variant-kernel510]
id = kernel510
name = kernel510
packages = kernel510
repository = kernel510
type = variant
`

func TestParseTreeInfoVariantRepos_UOS(t *testing.T) {
	got := parseTreeInfoVariantRepos([]byte(uosTreeInfo))
	want := []treeVariantRepo{
		{Dir: "AppStream", PkgDir: "Packages"},
		{Dir: "BaseOS", PkgDir: "Packages"},
		{Dir: "kernel510", PkgDir: ""}, // 包直接放在变体目录根
	}
	if len(got) != len(want) {
		t.Fatalf("variant 数量不符: got=%+v want=%+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 个 variant 不符: got=%+v want=%+v", i, got[i], want[i])
		}
	}
}

// [general] 段的 repository/packagedir 不属于任何 [variant-*]，不得被当成仓库；
// RHEL6 的 Server/repodata 写法要规整成一级目录 Server。
func TestParseTreeInfoVariantRepos_GeneralAndRHEL6(t *testing.T) {
	data := `[general]
packagedir = Packages
repository = Server/repodata
variant = Server

[variant-Server]
id = Server
packages = Packages
repository = Server/repodata
`
	got := parseTreeInfoVariantRepos([]byte(data))
	if len(got) != 1 || got[0] != (treeVariantRepo{Dir: "Server", PkgDir: "Packages"}) {
		t.Fatalf("RHEL6 variant 规整不符: %+v", got)
	}
}

func TestNormalizeVariantRepoDir_RejectsTraversalAndNesting(t *testing.T) {
	bad := []string{"", ".", "..", "../x", "/abs", "a/b/c", "Base\\OS\\sub", "x..y"}
	for _, in := range bad {
		if out := normalizeVariantRepoDir(in); out != "" {
			t.Fatalf("不安全值 %q 应被拒绝，却得到 %q", in, out)
		}
	}
	if out := normalizeVariantRepoDir("BaseOS/repodata"); out != "BaseOS" {
		t.Fatalf("Server/repodata 应规整为一级目录，得到 %q", out)
	}
	if out := normalizeVariantRepoDir("AppStream/"); out != "AppStream" {
		t.Fatalf("末尾斜杠应被剥掉，得到 %q", out)
	}
}

func TestNormalizeVariantPkgDir(t *testing.T) {
	cases := []struct{ dir, packages, want string }{
		{"BaseOS", "BaseOS/Packages", "Packages"},
		{"AppStream", "AppStream/Packages", "Packages"},
		{"kernel510", "kernel510", ""},
		{"BaseOS", "Packages", "Packages"},
		{"BaseOS", "BaseOS/Packages/sub", ""}, // 只支持一层包目录
		{"BaseOS", "../Packages", ""},
	}
	for _, tc := range cases {
		if got := normalizeVariantPkgDir(tc.dir, tc.packages); got != tc.want {
			t.Fatalf("normalizeVariantPkgDir(%q,%q)=%q want=%q", tc.dir, tc.packages, got, tc.want)
		}
	}
}

// variant 解析必须忽略注释行与没有 repository 声明的段。
func TestParseTreeInfoVariantRepos_IgnoresNoise(t *testing.T) {
	data := "; WARNING.0 = comment\n[variant-Custom]\npackages=Custom\n"
	if got := parseTreeInfoVariantRepos([]byte(data)); len(got) != 0 {
		t.Fatalf("没有 repository 声明时不应产出仓库: %+v", got)
	}
}
