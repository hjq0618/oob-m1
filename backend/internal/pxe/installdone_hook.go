package pxe

// installdone_hook.go —— 给「应答产物」统一补装机完成回执。
//
// 背景：完成回执（目标机装完回打 /pxe/install/done?mac=）原先是内置 kickstart
// 渲染器里硬拼的一段 shell（profile_answer.go: kickstartInstallDoneCommand），
// 结果只有「由内置结构化 kickstart 渲染」的应答才带得出去：
//   - 用户在 装模板 页自建的纯文本 kickstart（走 renderAnswerBody）不带；
//   - preseed（Debian/Ubuntu d-i）无论内置还是自建都不带。
// 后果是任务永远停不到「完成」阶段（15 min 后被判 T-84 超时），有 Redfish 资产的
// 机器也不会自动把下次启动改到硬盘，现场只能人工收口。
//
// 本文件在产物落盘前统一后处理，按应答族补回执：
//   - kickstart → 末尾追加 %post ... %end 段；
//   - preseed   → 并入已有 d-i preseed/late_command 行（单值键，不能另起一行覆盖）；
//   - autoyast  → 在 <profile> 内插 <scripts><post-scripts>（profile.rng 按字母序，
//     插在 <software> 前最稳；顺序不合法 YaST 会整份拒绝、装机直接停摆）；
//   - autoinstall → 在 cloud-init 的 late-commands 列表末尾追加一项；
//   - windows   → 不注入（走 WinPE install.bat 的 receipt_done 探针回打同一路径）。
//
// 九格整机闭环（kickstart/preseed/autoinstall/autoyast × BIOS/UEFI + windows 合一）
// 见 docs/应答回执闭环台账.csv。
//
// 幂等：产物里已出现 installDonePath 时原样返回，绝不重复追加。
// 安全：回执只带 MAC（12 位十六进制），不带资产名/凭据/口令；地址取自本次
// 安装源 URL 的 scheme://host:port，取不到就放弃注入（不生成必然打不通的请求）。

import (
	"log/slog"
	"strings"
)

// installDoneHookKind 返回需要补回执的应答族：kickstart / preseed / autoyast /
// autoinstall，或空串（不处理）。
func installDoneHookKind(effectiveOS string, ubuntuAutoinstall, debianPreseed, suseAuto bool) string {
	if ubuntuAutoinstall {
		return "autoinstall"
	}
	if suseAuto {
		return "autoyast"
	}
	switch effectiveOS {
	case "windows":
		return "" // Windows 走 WinPE/install.bat 链路，回执不在这条链上
	case "debian":
		return "preseed"
	}
	if debianPreseed {
		return "preseed"
	}
	return "kickstart"
}

// installDoneURLFor 组装回执绝对地址；MAC 或安装源不合法时返回空串（调用方放弃注入）。
func installDoneURLFor(mac, installURL string) string {
	m := macKey(mac)
	if m == "" {
		return ""
	}
	base, ok := installBaseURL(installURL)
	if !ok {
		return ""
	}
	return base + installDonePath + "?mac=" + m
}

// installDoneShellCommand 生成回执命令（与内置 kickstart 渲染器同源口径）。
// curl → wget → bash /dev/tcp 三级兜底，全部失败也吞掉，绝不影响装机。
func installDoneShellCommand(mac, installURL string) string {
	mac = macKey(mac)
	if mac == "" {
		return ""
	}
	base, ok := installBaseURL(installURL)
	if !ok {
		return ""
	}
	host, port, hpOK := installDoneHostPort(installURL)
	var b strings.Builder
	b.WriteString("(curl -fsS --max-time 5 '" + base + installDonePath + "?mac=" + mac + "' >/dev/null 2>&1")
	b.WriteString(" || wget -q -t 1 -O- '" + base + installDonePath + "?mac=" + mac + "' >/dev/null 2>&1")
	if hpOK {
		b.WriteString(" || (exec 3<>/dev/tcp/" + host + "/" + port + " && printf 'GET " + installDonePath + "?mac=" + mac + " HTTP/1.0\\r\\n\\r\\n' >&3 && cat <&3 >/dev/null)")
	}
	b.WriteString(") >/dev/null 2>&1 || true\n")
	return b.String()
}

// ensureInstallDoneHook 按应答族给产物补回执段（幂等）。
func ensureInstallDoneHook(body []byte, kind, mac, installURL string) []byte {
	slog.Info("install done hook", "kind", kind, "mac", macKey(mac), "url", installURL, "len", len(body))
	if kind == "" || len(body) == 0 {
		return body
	}
	if strings.Contains(string(body), installDonePath) {
		return body
	}
	cmd := installDoneShellCommand(mac, installURL)
	if cmd == "" {
		return body
	}
	switch kind {
	case "kickstart":
		var b strings.Builder
		b.Write(body)
		if !strings.HasSuffix(string(body), "\n") {
			b.WriteString("\n")
		}
		b.WriteString("%post\n")
		b.WriteString(cmd)
		b.WriteString("%end\n")
		return []byte(b.String())
	case "preseed":
		// d-i 的 late_command 是**单值**键（同名键后写会覆盖先写），内置 Debian 模板
		// 已经用这一行回写 hostname。直接再追加一行会互相覆盖：要么丢 hostname，
		// 要么丢回执。因此这里只做「并入已有行」——按 d-i 文档的「分号分隔多条命令」
		// 追加到同一行末；没有已有行时才新建。
		url := ""
		if base, ok := installBaseURL(installURL); ok {
			url = base + installDonePath + "?mac=" + macKey(mac)
		}
		if url == "" {
			return body
		}
		cmd := "; sh -c 'wget -qO- " + url + " >/dev/null 2>&1 || true'"
		const lateKey = "d-i preseed/late_command string "
		lines := strings.Split(string(body), "\n")
		merged := false
		for i, ln := range lines {
			trimmed := strings.TrimSpace(ln)
			if !strings.HasPrefix(trimmed, lateKey) {
				continue
			}
			lines[i] = strings.TrimRight(ln, "\r") + cmd
			merged = true
			break
		}
		if !merged {
			var b strings.Builder
			b.Write(body)
			if !strings.HasSuffix(string(body), "\n") {
				b.WriteString("\n")
			}
			b.WriteString(lateKey + "sh -c 'wget -qO- " + url + " >/dev/null 2>&1 || true'\n")
			return []byte(b.String())
		}
		return []byte(strings.Join(lines, "\n"))
	case "autoyast":
		// AutoYaST 只认 <profile> 里的 <scripts>（pre-scripts/post-scripts），
		// 纯文本追加不会被执行。profile.rng 是按字母顺序的 sequence：<scripts>
		// 排在 <software> 之前，因此插到 `  <software>` 行前最稳；找不到就退回
		// 插在 </profile> 前（元素顺序不合法时 YaST 会整份拒绝，装机直接停摆，
		// 所以优先走已知正确位置）。
		script := "#!/bin/sh\n" + cmd + "exit 0\n"
		scriptXML := "    <script>\n" +
			"      <filename>oob-install-done.sh</filename>\n" +
			"      <interpreter>shell</interpreter>\n" +
			"      <source><![CDATA[" + script + "]]></source>\n" +
			"    </script>\n"
		body := string(body)
		// 已有 post-scripts 列表：把脚本塞进该列表末尾，不再新建 <scripts>。
		if idx := strings.Index(body, "</post-scripts>"); idx >= 0 {
			return []byte(body[:idx] + scriptXML + body[idx:])
		}
		block := "<scripts>\n  <post-scripts config:type=\"list\">\n" + scriptXML + "  </post-scripts>\n</scripts>\n"
		// 已有 <scripts>（但无 post-scripts）：在 </scripts> 前补一个列表。
		if idx := strings.Index(body, "</scripts>"); idx >= 0 {
			return []byte(body[:idx] + "  <post-scripts config:type=\"list\">\n" + scriptXML + "  </post-scripts>\n" + body[idx:])
		}
		if idx := strings.Index(body, "<software>"); idx >= 0 {
			lineStart := strings.LastIndex(body[:idx], "\n") + 1
			return []byte(body[:lineStart] + block + body[lineStart:])
		}
		if idx := strings.LastIndex(body, "</profile>"); idx >= 0 {
			return []byte(body[:idx] + block + body[idx:])
		}
		return []byte(body + block)
	case "autoinstall":
		// cloud-init 的 late-commands 是列表；追加一条即可，sh -c 里再拼回执命令。
		item := "    - sh -c '" + strings.ReplaceAll(strings.TrimSpace(cmd), "'", "'\"'\"'") + "'\n"
		body := string(body)
		lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
		inserted := false
		for i, ln := range lines {
			if strings.TrimSpace(ln) != "late-commands:" {
				continue
			}
			// 找出该节最后一个列表项（缩进比 key 深、以 "- " 开头）的位置。
			last := i
			for j := i + 1; j < len(lines); j++ {
				t := strings.TrimSpace(lines[j])
				if t == "" {
					continue
				}
				indent := len(lines[j]) - len(strings.TrimLeft(lines[j], " "))
				if indent <= len(ln)-len(strings.TrimLeft(ln, " ")) && !strings.HasPrefix(t, "- ") {
					break
				}
				if strings.HasPrefix(t, "- ") {
					last = j
				}
			}
			lines = append(lines[:last+1], append([]string{strings.TrimRight(item, "\n")}, lines[last+1:]...)...)
			inserted = true
			break
		}
		if !inserted {
			// 没有 late-commands 节：在 autoinstall: 下补一节。
			for i, ln := range lines {
				if strings.TrimSpace(ln) == "autoinstall:" {
					lines = append(lines[:i+1], append([]string{"  late-commands:", strings.TrimRight(item, "\n")}, lines[i+1:]...)...)
					inserted = true
					break
				}
			}
		}
		if !inserted {
			return []byte(body)
		}
		return []byte(strings.Join(lines, "\n") + "\n")
	}
	return body
}
