package web

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"strings"
)

// builtinTemplates 只承载「不依赖前端真源」的最小片段：
// 安全边界失败（403/400/405）与 500 的最小 Toast，以及 C-19 常量页的模板包装。
// 业务片段一律使用 frontend 真源模板，禁止在后端写第二份 HTML。
const builtinTemplates = `
{{define "min_toast"}}<div class="wb-toast wb-toast--error" role="status"><span>{{.Message}}</span></div>{{end}}
{{define "min_error"}}<div class="wb-toast wb-toast--error" role="alert"><span>{{.Message}}</span></div>{{end}}
`

// Renderer 持有一次解析的 html/template 集合（前端真源 + 最小内置片段）。
type Renderer struct{ t *template.Template }

func funcMap() template.FuncMap {
	return template.FuncMap{
		"T":        Text,
		"safeHTML": func(s string) template.HTML { return template.HTML(s) },
		"add":      func(a, b int) int { return a + b },
		"sub":      func(a, b int) int { return a - b },
	}
}

// NewRenderer 解析 templates/*.html（ParseFS，绝不使用 LoadHTMLGlob），
// 并做 embed 自检：至少一个模板文件 + 每个片段可解析。
func NewRenderer() (*Renderer, error) {
	t := template.New("oob-m1").Funcs(funcMap()).Option("missingkey=zero")
	files, err := fs.Glob(FS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("glob embedded templates: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("embedded templates unavailable (ParseFS would fail)")
	}
	parsed, err := t.ParseFS(FS, files...)
	if err != nil {
		return nil, fmt.Errorf("ParseFS templates: %w", err)
	}
	t = parsed
	if t.Lookup("layout.html") == nil {
		return nil, fmt.Errorf("embedded layout.html missing")
	}
	t, err = t.Parse(builtinTemplates)
	if err != nil {
		return nil, fmt.Errorf("parse builtin minimal fragments: %w", err)
	}
	return &Renderer{t: t}, nil
}

func (r *Renderer) Template() *template.Template { return r.t }

func (r *Renderer) Has(name string) bool { return r.t.Lookup(name) != nil }

// Render 渲染单个命名模板为字符串（片段唯一根由前端模板保证）。
func (r *Renderer) Render(name string, data any) (string, error) {
	var buf bytes.Buffer
	if err := r.t.ExecuteTemplate(&buf, name, data); err != nil {
		return "", fmt.Errorf("render %s: %w", name, err)
	}
	return buf.String(), nil
}

// innerOfFragment 把「带稳定根 id 的片段」剥成内部内容，用于整页首次装配：
// 例如 assets.html 已有 <div id="asset-table">，若把 asset_table.html 整段塞进去
// 会产生双重 #asset-table id。E-05 / E-03 的独立响应仍返回完整片段（根 id 保留）。
func innerOfFragment(html, id string) string {
	marker := `<div id="` + id + `"`
	i := strings.Index(html, marker)
	if i < 0 {
		return html
	}
	j := strings.IndexByte(html[i:], '>')
	if j < 0 {
		return html
	}
	body := html[i+j+1:]
	k := strings.LastIndex(body, "</div>")
	if k < 0 {
		return html
	}
	return body[:k]
}
