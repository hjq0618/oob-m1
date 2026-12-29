package web

// OsFields 是「按 target_os 渲染的结构化应答表单」字段投影契约（v4 C1 共享片段）。
//
// 用途：/pxe 一键装机页（A 路）把后端装机配置 / 表单值映射进本结构，再 include
// 片段模板 templates/_pxe_os_fields.html 的具名模板；/pxe-config 方案模板表单由
// 前端 JS 回填，不经过本结构。字段命名与 internal/pxe installProfile 的 JSON 键
// 一一对应，便于双向映射，不引入后端不消费的字段。
type OsFields struct {
	// IsWindows 决定片段按 Windows 组还是 Linux 组渲染（对应 target_os == "windows"）。
	IsWindows bool

	// Override 标记本次渲染的是「一键装机的本次覆盖层」：该层的每个下拉首项
	// 必须是「不覆盖（沿用方案）」的空值项且默认选中，否则默认值会静默覆盖
	// 方案模板里已保存的分区/桌面设置（现场反馈：模板写了高级分区+桌面，
	// 到一键装机还得再选一遍）。模板编辑页（/pxe-config）保持 false。
	Override bool

	// ---- Linux 子字段（非 Windows 组渲染；answer_format 仅 Ubuntu 生效）----
	// InstallMode（install_mode）：v5 第一组已从前端表单下线（3.1），控件不再渲染、
	// JS 不再序列化；结构字段保留仅为兼容老模板 body 反序列化，不参与新表单投影。
	InstallMode  string // install_mode：text | graphical
	AnswerFormat string // answer_format：""(autoinstall) | preseed
	Partition    string // partition：auto | custom
	RootSize     string // root_size（GB，0=用满剩余）
	BootSize     string // boot_size（GB，0=不创建）
	SwapSize     string // swap_size（GB，0=不创建）
	HomeSize     string // home_size（GB，0=用满剩余）
	LVM          bool   // lvm：JSON boolean
	CustomPart   string // custom_part：手写 kickstart part 指令（兼容老模板）
	Desktop      string // desktop：none | ukui | gnome | ubuntu-desktop

	// ---- Windows 子字段（Windows 组渲染；product_key 不在本结构内：
	// 产品密钥只在 /pxe 当次填写，不入库、不进模板 body，见 C2 调查表）----
	WinImageMode     string           // win_image_mode：index | name
	WinImageKey      string           // win_image_key：索引序号或镜像名
	WinSourcePath    string           // win_source_path：留空回退默认 install.wim
	WinPartitionMode string           // win_partition_mode：auto | custom
	WinPartitions    []OsWinPartition // win_partitions：仅 custom 模式提交
	// WinVolumes 是当前介质可解析出的 WIM 卷清单（2.6）：非空时 win_image_key
	// 渲染为候选下拉；空（介质无法解析 / 无清单）时退回文本输入并附预检失败提示。
	// 数据由 handler 按当前 iso_sha12 调 pxe.MediaWIMVolumes 填充；JSON 键 index/name/edition
	// 与 internal/pxe.WIMVolume 契约对齐。
	WinVolumes []OsWimVolume
}

// OsWimVolume 对应 Windows install.wim 内一条镜像卷（index / name / edition）。
// JSON 键与 internal/pxe.WIMVolume 一一对应；模板选项文案为「index — name (edition)」。
type OsWimVolume struct {
	Index   int    `json:"index"`
	Name    string `json:"name"`
	Edition string `json:"edition"`
}

// OsWinPartition 对应 Windows 自定义分区行（data-wb-partition-field 五个单元格）。
// Type/FS 为表单侧小写枚举；SizeGB 为十进制整数字符串（"0"=Extend 用满剩余）。
type OsWinPartition struct {
	Type   string `json:"type"`
	SizeGB string `json:"size_gb"`
	FS     string `json:"fs"`
	Letter string `json:"letter"`
	Label  string `json:"label"`
}
