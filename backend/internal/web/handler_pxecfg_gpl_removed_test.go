package web

// handler_pxecfg_gpl_removed_test.go —— GPL 引导镜像模板类别下线后的回归。
//
// 关注点（用户拍板「删」的口径）：
//   - 页面不再有 kind=gpl 的模板管理 UI（列表 / 创建表单 / 一键另存 / 方案下拉）；
//   - GPL 区的资源清单与自备二进制导入仍在（引导镜像的事实源在那里）；
//   - /templates 拒收 kind=gpl，/ui/templates?kind=gpl 返回空数组；
//   - ③ 预检不再要求 gpl_id，方案里残留的历史 gpl_id 既不影响预检也不影响备料。

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPxeConfig_NoGplTemplateKind(t *testing.T) {
	e, _ := newTemplateTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config 应 200，得到 %d", w.Code)
	}
	b := w.Body.String()

	// 引导镜像事实源仍在：资源清单 + 自备二进制导入表单。
	for _, want := range []string{`id="pxe-resources"`, `id="pxe-gpl-import-form"`, `name="asset_name"`} {
		if !strings.Contains(b, want) {
			t.Fatalf("GPL 区应保留资源导入，缺少 %q", want)
		}
	}

	// 四件套全部下线：列表挂载点、创建表单、一键另存按钮、方案下拉。
	for _, gone := range []string{
		`data-wb-template-kind="gpl"`,
		`data-wb-template-list="gpl"`,
		`data-wb-save-current="gpl"`,
		`data-wb-template-select="gpl"`,
		`data-wb-template-count="gpl"`,
		`name="gpl_id"`,
		`GPL 引导镜像模板`,
	} {
		if strings.Contains(b, gone) {
			t.Fatalf("GPL 模板类别已下线，页面不应再含 %q", gone)
		}
	}

	// 方案表单的三类引用仍在，iPXE 菜单收进「高级」折叠块但字段不变。
	for _, want := range []string{
		`data-wb-template-select="iso"`, `data-wb-template-select="answer"`, `data-wb-template-select="ipxe"`,
		`class="wb-form__advanced"`, `name="ipxe_id"`,
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("方案表单应保留 %q", want)
		}
	}
}

func TestTemplateAPI_RejectsGplKind(t *testing.T) {
	e, repo := newTemplateTestEnv(t)

	w := postTpl(t, e, "/templates", url.Values{
		"kind": {"gpl"}, "name": {"引导描述符"}, "body": {`{"path":"boot/undionly.kpxe"}`},
	})
	if !strings.Contains(w.Header().Get("HX-Trigger"), `"level":"error"`) {
		t.Fatalf("kind=gpl 必须被拒并回 error Toast，得到 %q", w.Header().Get("HX-Trigger"))
	}
	assertASCIIToast(t, w.Header().Get("HX-Trigger"))

	if rows, err := repo.List("gpl"); err != nil || len(rows) != 0 {
		t.Fatalf("kind=gpl 不得落库: rows=%d err=%v", len(rows), err)
	}

	w = req(t, e.router, http.MethodGet, "/ui/templates?kind=gpl", testHost, nil, nil, "")
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("kind=gpl 列表应返回 []，得到 %q", w.Body.String())
	}
}

// TestPlanPreflight_NoGplRequired 锁定预检口径：iso + answer 齐备即可装，
// gpl_id 不再参与判定（含历史 body 残留 gpl_id 的方案）。
func TestPlanPreflight_NoGplRequired(t *testing.T) {
	e, repo := newTemplateTestEnv(t)
	isoID, err := repo.Create("iso", "麒麟ISO", `{"os_key":"kylin"}`, "")
	if err != nil {
		t.Fatal(err)
	}
	answerID, err := repo.Create("answer", "麒麟应答", "# ks", "")
	if err != nil {
		t.Fatal(err)
	}

	// 历史方案：body 里还带着已删除的 gpl_id（引用一个不存在的模板 id）。
	planID, err := repo.Create("batch", "旧方案",
		`{"iso_id":"`+itoa(isoID)+`","answer_id":"`+itoa(answerID)+`","gpl_id":"2"}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, cls := e.app.planPreflight(planID); got != "✅可装" || cls != "ok" {
		t.Fatalf("iso+answer 齐备应可装（gpl 不再必填），得到 %q/%q", got, cls)
	}

	// 缺应答 → ⚠缺应答；不会再出现「⚠缺引导镜像」。
	onlyISO, err := repo.Create("batch", "只引用ISO", `{"iso_id":"`+itoa(isoID)+`","gpl_id":"2"}`, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := e.app.planPreflight(onlyISO); got != "⚠缺应答" {
		t.Fatalf("缺应答应报 ⚠缺应答，得到 %q", got)
	}

	if got, _ := e.app.planPreflight(1 << 20); got != "⚠方案不存在" {
		t.Fatalf("不存在的方案应报 ⚠方案不存在，得到 %q", got)
	}
}
