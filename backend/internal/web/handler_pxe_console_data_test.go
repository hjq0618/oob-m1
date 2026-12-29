package web

// handler_pxe_console_data_test.go —— N-new-1 回归：#pxe-console-data 数据岛必须是
// 一次编码的合法 JSON，前端单次 JSON.parse 即得对象（不得是被二次编码的字符串）。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"oob-m1/internal/asset"
	"oob-m1/internal/pxe"
	"oob-m1/internal/store"
)

// consoleDataStub 覆盖 ISOList，返回带 sha12/os_key 的 iso-image 介质，供数据岛断言。
type consoleDataStub struct {
	stubPXE
}

func (consoleDataStub) ISOList() ([]pxe.ISOEntry, error) {
	return []pxe.ISOEntry{{
		RelName: "iso/4b257cb5418e/centos-7.9.iso",
		Name:    "centos-7.9.iso",
		Kind:    "iso-image",
		SHA12:   "4b257cb5418e",
		OSKey:   "centos-rhel",
	}}, nil
}

var consoleIslandRe = regexp.MustCompile(`(?s)<script type="application/json" id="pxe-console-data">(.*?)</script>`)

// TestPxe_ConsoleDataIsland_SingleParseObject 锁定 N-new-1 渲染产物：
//
//	① 抽取数据岛后单次 json.Unmarshal 即得对象（结果不是 string）；
//	② plans 非空、isos 每条含 sha12 与 os_key、assets 非空；
//	③ 前端等价校验：单次 parse 后 plans[0].id / assets[0].id 不为空。
//
// 不做「包含 plans 字样」这类弱断言；二次编码时单次 parse 会得到字符串，用例必须失败。
func TestPxe_ConsoleDataIsland_SingleParseObject(t *testing.T) {
	e := newTestEnv(t)

	// 种子资产（白名单投影：id/name/bmc_ip/protocol）。
	if res := e.app.svc.Create(asset.Input{Name: "node-01", BMCIp: "192.0.2.11", Protocol: "IPMI"}); !res.OK {
		t.Fatalf("种子资产创建失败: %+v", res)
	}

	// 种子装机方案（kind=batch）。
	db, err := store.Open(t.TempDir() + "/console-data.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	repo := store.NewTemplateRepo(db)
	e.app.SetTemplates(repo)
	if _, err := repo.Create("batch", "PLAN1",
		`{"target_os":"centos-rhel","os_version":"7.9"}`, "测试方案"); err != nil {
		t.Fatalf("种子方案创建失败: %v", err)
	}

	e.app.SetPXE(consoleDataStub{})

	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	m := consoleIslandRe.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatal("缺少 #pxe-console-data 数据岛")
	}
	island := strings.TrimSpace(m[1])

	// ① 单次 unmarshal 即得对象；若得到字符串，说明被二次编码。
	var raw any
	if err := json.Unmarshal([]byte(island), &raw); err != nil {
		t.Fatalf("数据岛单次 JSON.parse 失败（非法 JSON）: %v；内容=%q", err, island)
	}
	if s, ok := raw.(string); ok {
		t.Fatalf("二次编码：单次 parse 得到字符串 %q，应为对象；需第二次 parse 才能取到 plans", s)
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("单次 parse 结果类型 %T，应为对象", raw)
	}

	// ② plans 非空；③ 单次 parse 等价校验：plans[0].id 非空。
	plans, _ := obj["plans"].([]any)
	if len(plans) == 0 {
		t.Fatal("plans 为空：方案回填数据源未下发")
	}
	p0, _ := plans[0].(map[string]any)
	if id, _ := p0["id"].(float64); id == 0 {
		t.Fatal("plans[0].id 为空：方案投影缺失主键")
	}

	isos, _ := obj["isos"].([]any)
	if len(isos) == 0 {
		t.Fatal("isos 为空：介质清单未下发")
	}
	for i, v := range isos {
		iso, _ := v.(map[string]any)
		if sha, _ := iso["sha12"].(string); sha == "" {
			t.Fatalf("isos[%d] 缺 sha12", i)
		}
		if _, hasKey := iso["os_key"]; !hasKey {
			t.Fatalf("isos[%d] 缺 os_key 字段", i)
		}
	}

	assets, _ := obj["assets"].([]any)
	if len(assets) == 0 {
		t.Fatal("assets 为空：资产清单未下发")
	}
	a0, _ := assets[0].(map[string]any)
	if id, _ := a0["id"].(float64); id == 0 {
		t.Fatal("assets[0].id 为空：资产投影缺失主键")
	}
}

// consolePreflightStub 覆盖 ISOList，返回多类介质（Windows 有卷 / Windows 无 install.wim /
// Linux / 未归类），供 v6 卷预检两态与原因文案断言。
type consolePreflightStub struct {
	stubPXE
	entries []pxe.ISOEntry
}

func (s consolePreflightStub) ISOList() ([]pxe.ISOEntry, error) { return s.entries, nil }

// seedWinManifest 在临时资产目录写一份只含 f651 install.wim + wim_volumes 的清单，
// 供 MediaWIMVolumes 走清单命中路径（不落真实 WIM 文件）。
func seedWinManifest(t *testing.T, dir, sha12 string, vols []pxe.WIMVolume) {
	t.Helper()
	m := map[string]any{
		"version": 1,
		"items": []map[string]any{{
			"name":        "iso/" + sha12 + "/sources/install.wim",
			"kind":        "wim",
			"os_key":      "windows",
			"present":     true,
			"wim_volumes": vols,
		}},
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("清单 JSON 序列化失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o600); err != nil {
		t.Fatalf("写临时清单失败: %v", err)
	}
}

// TestPxe_ConsoleData_WinPreflightTwoStates（v6）：payload isos 每条带 win_volumes /
// preflight / preflight_text。f651 类介质清单有 4 卷 → ok + 4 候选；Win10 类介质只有
// install.esd（清单无 install.wim 条目）→ no_install_wim + 具体原因文案；Linux 介质不
// 解析卷清单；未归类介质单独标 unclassified。
func TestPxe_ConsoleData_WinPreflightTwoStates(t *testing.T) {
	e := newTestEnv(t)
	dir := t.TempDir()
	t.Setenv(pxe.EnvAssetDir, dir)
	seedWinManifest(t, dir, "f651cf4972bc", []pxe.WIMVolume{
		{Index: 1, Name: "SERVERSTANDARDCORE", Edition: "ServerStandard / Server Core"},
		{Index: 2, Name: "SERVERSTANDARD", Edition: "ServerStandard / Server"},
		{Index: 3, Name: "SERVERDATACENTERCORE", Edition: "ServerDatacenter / Server Core"},
		{Index: 4, Name: "SERVERDATACENTER", Edition: "ServerDatacenter / Server"},
	})

	entries := []pxe.ISOEntry{
		{RelName: "iso/f651cf4972bc/win2019.iso", Name: "win2019.iso", Kind: "iso-image", SHA12: "f651cf4972bc", OSKey: "windows"},
		{RelName: "iso/f651cf4972bc/sources/install.wim", Name: "install.wim", Kind: "wim", SHA12: "f651cf4972bc"},
		{RelName: "iso/aaaaaaaaaaaa/win10.esd.iso", Name: "win10.esd.iso", Kind: "iso-image", SHA12: "aaaaaaaaaaaa", OSKey: "windows"},
		{RelName: "iso/4b257cb5418e/centos.iso", Name: "centos.iso", Kind: "iso-image", SHA12: "4b257cb5418e", OSKey: "centos-rhel"},
		{RelName: "iso/bbbbbbbbbbbb/unknown.iso", Name: "unknown.iso", Kind: "iso-image", SHA12: "bbbbbbbbbbbb", OSKey: ""},
	}
	e.app.SetPXE(consolePreflightStub{entries: entries})

	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	m := consoleIslandRe.FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatal("缺少 #pxe-console-data 数据岛")
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &obj); err != nil {
		t.Fatalf("数据岛 JSON 解析失败: %v", err)
	}
	isos, _ := obj["isos"].([]any)
	bySha := map[string]map[string]any{}
	for _, v := range isos {
		iso, _ := v.(map[string]any)
		if sha, _ := iso["sha12"].(string); sha != "" {
			bySha[sha] = iso
		}
	}

	// ① f651：ok + 4 卷候选。
	okISO := bySha["f651cf4972bc"]
	if okISO == nil {
		t.Fatal("f651 介质未进 payload isos")
	}
	if pf, _ := okISO["preflight"].(string); pf != winPFOK {
		t.Fatalf("f651 preflight=%q，期望 %q", pf, winPFOK)
	}
	vols, _ := okISO["win_volumes"].([]any)
	if len(vols) != 4 {
		t.Fatalf("f651 win_volumes=%d，期望 4", len(vols))
	}
	if txt, _ := okISO["preflight_text"].(string); txt == "" {
		t.Fatal("f651 缺 preflight_text")
	}

	// ② Win10（无 install.wim 条目）：no_install_wim + 具体原因文案，不下发卷清单。
	noWim := bySha["aaaaaaaaaaaa"]
	if noWim == nil {
		t.Fatal("Win10 介质未进 payload isos")
	}
	if pf, _ := noWim["preflight"].(string); pf != winPFNoInstallWIM {
		t.Fatalf("Win10 preflight=%q，期望 %q", pf, winPFNoInstallWIM)
	}
	if vols, _ := noWim["win_volumes"].([]any); len(vols) != 0 {
		t.Fatalf("Win10 不应下发卷清单，实际 %v", vols)
	}
	if txt, _ := noWim["preflight_text"].(string); !strings.Contains(txt, "install.wim") {
		t.Fatalf("no_install_wim 文案应指明未提取 install.wim，实际 %q", txt)
	}

	// ③ Linux 介质：不解析卷清单，preflight 留空。
	linux := bySha["4b257cb5418e"]
	if linux == nil {
		t.Fatal("CentOS 介质未进 payload isos")
	}
	if pf, _ := linux["preflight"].(string); pf != "" {
		t.Fatalf("Linux 介质 preflight 应留空，实际 %q", pf)
	}
	if _, has := linux["win_volumes"]; has {
		t.Fatal("Linux 介质不应下发 win_volumes 字段")
	}

	// ④ 未归类：unclassified。
	unclassified := bySha["bbbbbbbbbbbb"]
	if pf, _ := unclassified["preflight"].(string); pf != winPFUnclassified {
		t.Fatalf("未归类介质 preflight=%q，期望 %q", pf, winPFUnclassified)
	}
}

// TestPxe_WinPreflightTextMapping（v6）：五种预检状态文案齐全、四类失败原因文案两两
// 不同；分类口径覆盖 parse_failed / no_install_wim / not_preflight / unclassified。
func TestPxe_WinPreflightTextMapping(t *testing.T) {
	for _, k := range []string{winPFOK, winPFUnclassified, winPFNoInstallWIM, winPFParseFailed, winPFNotPreflight} {
		if strings.TrimSpace(winPreflightText[k]) == "" {
			t.Fatalf("preflight %s 缺服务端文案", k)
		}
	}
	texts := map[string]string{}
	for k, v := range winPreflightText {
		if dup, ok := texts[v]; ok {
			t.Fatalf("文案重复：%s 与 %s 共用同一句", dup, k)
		}
		texts[v] = k
	}

	dir := t.TempDir()
	t.Setenv(pxe.EnvAssetDir, dir) // 清单目录为空：MediaWIMVolumes 恒 false。

	// parse_failed：ISOList 有 install.wim 条目但清单无卷、解析不出。
	wimEntry := pxe.ISOEntry{RelName: "iso/cccccccccccc/sources/install.wim", Name: "install.wim", Kind: "wim", SHA12: "cccccccccccc"}
	if _, pf, _ := classifyWinPreflight([]pxe.ISOEntry{wimEntry}, true, "cccccccccccc", "windows"); pf != winPFParseFailed {
		t.Fatalf("有 wim 条目但解析失败 → %q，期望 %q", pf, winPFParseFailed)
	}
	// no_install_wim：ISOList 无 install.wim 条目。
	if _, pf, _ := classifyWinPreflight(nil, true, "dddddddddddd", "windows"); pf != winPFNoInstallWIM {
		t.Fatalf("无 wim 条目 → %q，期望 %q", pf, winPFNoInstallWIM)
	}
	// not_preflight：清单暂不可用（listOK=false）。
	if _, pf, _ := classifyWinPreflight(nil, false, "eeeeeeeeeeee", "windows"); pf != winPFNotPreflight {
		t.Fatalf("清单不可用 → %q，期望 %q", pf, winPFNotPreflight)
	}
	// unclassified：os_key 为空。
	if _, pf, _ := classifyWinPreflight(nil, true, "ffffffffffff", ""); pf != winPFUnclassified {
		t.Fatalf("未归类 → %q，期望 %q", pf, winPFUnclassified)
	}
	// Linux：不做卷预检，状态留空。
	if _, pf, _ := classifyWinPreflight(nil, true, "4b257cb5418e", "centos-rhel"); pf != "" {
		t.Fatalf("Linux 介质 preflight 应留空，实际 %q", pf)
	}
}
