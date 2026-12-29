package probe

// SetRunningForTest 是跨包 httptest 契约用例的显式测试钩子：
// internal/web 的 TestProbe_BatchDuplicateTriggerT41 需要确定性地模拟
// 「一次批量探活尚在进行中」，才能验证重复触发返回 T-41 而非重复发起连接。
//
// Runner.running 是私有原子标志，跨包不可直接写；用真实并发去卡时间窗会引入
// 不稳定竞争，故提供此钩子。生产路径（main → web → RunBatch）从不调用它，
// 它不读写任何业务数据、不改变 RunBatch 的 CAS 语义。
func (r *Runner) SetRunningForTest(v bool) { r.running.Store(v) }
