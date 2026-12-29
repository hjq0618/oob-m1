# M4 自研 kickstart 应答模板（RHEL / CentOS / Kylin / UOS 系）。
# 自有许可证纯文本。所有敏感值一律占位符，本工具绝不内嵌真实口令/密钥/域凭据。
# 变量经白名单校验 + 转义后注入；渲染后不得残留任何未替换占位符。

lang en_US.UTF-8
keyboard us
timezone UTC --utc
# network 整行（NETWORK_LINE）与安装源 URL（INSTALL_URL）由 templates.go 的
# renderTemplate 按 DHCPMode / manifest 条件化注入：完全 DHCP 时用 bootproto=dhcp、
# 不再写死静态 IP；off/空 时保留原静态写法。安装源 URL 必带 HTTPPort 端口，指向
# manifest 中真实登记的 kind=iso-image 整盘 ISO；无介质时退化为 /iso/ 并告警。
# 二者含空格 / 等号（模板字面量语法），在 substitute 之前由已校验组件拼装注入，
# 渲染后仍由 substitute + assertNoPlaceholder 断言无任何残留占位符。
# 控制台模板预览（RenderTemplate）与一键装机（PrepareInstall）共用此入口。
network --bootproto=dhcp --hostname=oob-node
url --url=http://127.0.0.1:8081/iso/
text
skipx

# 口令占位符：请客户在部署时用自有值替换 __SET_BY_ADMIN__，本工具不提供真实口令。
rootpw --plaintext __SET_BY_ADMIN__
firewall --disabled
selinux --disabled

bootloader --location=mbr
clearpart --all --initlabel
autopart

%packages
# 用 core 组做最小安装：麒麟 V10 comps 无 minimal 环境（真实 id 为
# minimal-environment，仅含 core 组），RHEL/Centos/UOS 同样有 core 组，
# 跨发行版通用；避免写旧的最小环境组名触发麒麟 Anaconda
# "missing groups or modules" 交互卡死。
@core
%end

%post
echo "OOB-M4 kickstart handoff complete; OS install progress is not observed by this tool."
%end
