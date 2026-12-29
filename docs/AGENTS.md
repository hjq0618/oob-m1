# AGENTS 规则（能力台账，唯一事实源）

适用于本仓库所有 AI / 人。

## 能力状态（V/U/N/X）只在一处维护

- 能力状态（已验证 V / 未验证 U）**只在 `docs/capability-ledger.csv` 改**，禁止直接改
  `backend/internal/pxe/capability.go` 里的状态字面量。
- `N`（产品未实现）与 `X`（目标系统不支持）仍写在 `capability.go` 的 `buildPartitionCapabilities()`；
  台账里写 N/X 与代码不一致会直接报错，属于设计保护。
- 新增格：先在 `capability.go` 建行（决定 N/X 还是 U），再在台账追加同名行。

## 改完台账必须跑生成器与测试

```
cd backend
go run ./cmd/gencap -ledger ../docs/capability-ledger.csv -out internal/pxe/capabilities_ledger.json
go test ./internal/pxe
```

- `capabilities_sync_test.go` 会比对内嵌 JSON 与台账；不同步即失败。
- `build.ps1` 先跑测试再编译，因此“忘了同步”无法产出 exe。
- 台账 `V` 行的 `证据` 与 `更新日期` 必须非空，否则生成器拒绝（禁止无证据写 V）。
- `介质标识` 填该格验收所用介质的 sha12；没有真实哈希填 `unrecorded`，不得编造。

## 证据按代际生效

- 台账的 `代际`（如 `debian12`、`el7+`、`ubuntu24.04`、`leap15.6`、`windows2019+`）不是装饰：
  运行期按当前介质的版本信号推导代际（Debian 用 repo_suite，Ubuntu/SUSE/El 用 os_version），
  代际不一致时该格自动降为 `U`，告警“证据失效”，不会继续宣称已验证。
- 只有跨大版本才需要重测；point release（12.11→12.12）不重测。

## 验收判据：零交互（2026-12-04 补）

- `V` 的定义是**全程零人工输入**，不是「最终状态正确」。确认框、按键、菜单选择、填表、
  登录、插拔介质、人工重启，只要发生一次，该格就是 `U`，并必须开缺陷条目。
- 人工步骤不得只写在「最近修改 / 说明」里当备注——那等于把缺陷降级成操作说明。
  判 `V` 时阻塞列只能是「无」或「已修复并整机复验」。
- 复用历史证据前核对三件事：判据是否同一套、环境组合是否覆盖（机器 / 控制器 / 固件 /
  网络模式都算不同组合）、原文里是否藏着人工步骤。只读矩阵里的 `V` 不算复核。
- 同族其他格写「全程无交互」时，本条不得以「选 Yes 后完成」通过。
- 判据细则见 `.user_skills/acceptance-evidence-gate`。

## 禁止事项

- 不得用单测通过代替整机验收；不得用一族通过描述全族通过。
- 不得为了让告警消失而改台账；只有真跑过整机并留存证据才能改 V。
- 未验证 ≠ 不支持：不要把 U 报成 T-130/T-131。
