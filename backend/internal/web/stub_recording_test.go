package web

// stub_recording_test.go —— recordingPXE 桩（阶段 4 收口后按现存用例重建）。
//
// 原来它定义在单台一键装机的测试文件里，随该入口一起下线后只剩少数链路仍在用：
//   - /pxe/config 保存（savedCfg）与 /pxe/service/enable（enableCfg）的端口口径断言（默认即 67/69）；
//   - /pxe/templates/render（gotIn / previewInput）的正文透传断言；
//   - GET /pxe 整页渲染（Console 等其余能力直接继承 stubPXE）。
// 因此这里只保留这三类记录字段，不再假装仍在驱动已下线的表单。

import (
	"oob-m1/internal/pxe"
)

// recordingPXE 记录保存/启用收到的配置与预览入参；其余能力继承 stubPXE。
type recordingPXE struct {
	stubPXE
	cfg          pxe.PXEConfig
	repoReady    bool
	savedCfg     pxe.PXEConfig
	enableCfg    pxe.PXEConfig
	gotIn        pxe.InstallInput
	previewInput pxe.InstallInput
}

func (r *recordingPXE) Config() (pxe.PXEConfig, error) { return r.cfg, nil }

func (r *recordingPXE) SaveConfig(cfg pxe.PXEConfig) error {
	r.savedCfg = cfg
	r.cfg = cfg
	return nil
}

func (r *recordingPXE) Enable(cfg pxe.PXEConfig, confirm string) (pxe.ServiceStatus, error) {
	r.enableCfg = cfg
	return pxe.ServiceStatus{State: "运行中", DHCPMode: cfg.DHCPMode}, nil
}

func (r *recordingPXE) PreviewInstall(in pxe.InstallInput) (pxe.InstallPlan, error) {
	r.gotIn = in
	r.previewInput = in
	return r.stubPXE.PreviewInstall(in)
}

// renderPreviewPXE 是渲染路由专用桩：按 err / plan 返回预览结果，同时记录入参。
// 只用于 /pxe/templates/render 的契约用例（计划层错误上浮、字段级高亮、成功路径产物）。
type renderPreviewPXE struct {
	recordingPXE
	plan pxe.InstallPlan
	err  error
}

func (r *renderPreviewPXE) PreviewInstall(in pxe.InstallInput) (pxe.InstallPlan, error) {
	r.gotIn = in
	r.previewInput = in
	return r.plan, r.err
}
