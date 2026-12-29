// Package pipeline 实现 M5 批量编排（DEC-M5-02）：进程内 fan-out 任务编排、
// 有界并发、逐项状态机、取消、审计旁路重建与优雅关闭。
//
// 红线（沿用 M5 安全裁定）：
//   - 绝不 import internal/cred；绝不读取 password_enc、绝不调用任何解密。
//   - 审计 DetailMasked 只含系统生成的状态文本，绝不含口令 / 密文 / 凭据值。
//   - PipelineItem / PipelineView 绝不暴露 bmc_ip、口令、密文；仅含 AssetID。
package pipeline

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// RetryPolicy 是批量任务的逐项重试策略。
type RetryPolicy struct {
	MaxRetries int           // 最大重试次数（额外尝试次数，不含首次）
	Backoff    time.Duration // 每次重试前的退避间隔
	PerItem    bool          // 是否对单个失败项做逐项重试；false 则不重试
}

// PipelineConfig 是批量编排的运行期配置。
type PipelineConfig struct {
	MaxConcurrency    int         // 单任务 fan-out 并发上限（默认 8，最小 1）
	Retry             RetryPolicy // 逐项重试策略
	AuditOnTransition bool        // 是否在阶段切换时旁路写审计（默认 true）
}

// 环境变量名常量（沿用 M5 冻结口径：仅本包读取，不含任何密钥值）。
const (
	EnvPipeMaxConcurrency = "OOB_PIPE_MAX_CONCURRENCY"
	EnvPipeRetry          = "OOB_PIPE_RETRY"
	EnvPipeBackoffMs      = "OOB_PIPE_BACKOFF_MS"
)

// defaultMaxConcurrency 是 MaxConcurrency 的默认值（env 为空或非法时回退）。
const defaultMaxConcurrency = 8

// LoadPipelineConfig 解析环境变量并回退默认值。
// 读取 OOB_PIPE_MAX_CONCURRENCY / OOB_PIPE_RETRY / OOB_PIPE_BACKOFF_MS；
// 任一为空或解析失败则保留默认值；解析结果已做归一化（>=1 / >=0）。
func LoadPipelineConfig() (PipelineConfig, error) {
	cfg := PipelineConfig{
		MaxConcurrency:    defaultMaxConcurrency,
		Retry:             RetryPolicy{MaxRetries: 0, Backoff: 0, PerItem: false},
		AuditOnTransition: true,
	}

	if v := strings.TrimSpace(os.Getenv(EnvPipeMaxConcurrency)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.MaxConcurrency = n
		}
	}
	if v := strings.TrimSpace(os.Getenv(EnvPipeRetry)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Retry.MaxRetries = n
		}
	}
	if v := strings.TrimSpace(os.Getenv(EnvPipeBackoffMs)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Retry.Backoff = time.Duration(n) * time.Millisecond
		}
	}

	// 归一化：保证 MaxConcurrency>=1（0 或负数 → 默认 8）、Backoff>=0、MaxRetries>=0。
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = defaultMaxConcurrency
	}
	if cfg.Retry.Backoff < 0 {
		cfg.Retry.Backoff = 0
	}
	if cfg.Retry.MaxRetries < 0 {
		cfg.Retry.MaxRetries = 0
	}
	return cfg, nil
}

// Validate 校验配置合法性（值接收者：仅报告，不修改；归一化由 LoadPipelineConfig
// 与 NewService 负责）。非法返回描述性错误。
func (c PipelineConfig) Validate() error {
	if c.MaxConcurrency < 1 {
		return fmt.Errorf("pipeline: MaxConcurrency must be >= 1, got %d", c.MaxConcurrency)
	}
	if c.Retry.MaxRetries < 0 {
		return fmt.Errorf("pipeline: Retry.MaxRetries must be >= 0, got %d", c.Retry.MaxRetries)
	}
	if c.Retry.Backoff < 0 {
		return fmt.Errorf("pipeline: Retry.Backoff must be >= 0, got %v", c.Retry.Backoff)
	}
	return nil
}
