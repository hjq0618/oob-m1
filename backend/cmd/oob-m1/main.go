// Command oob-m1 是 M1「基础与连接中心」的唯一入口。
// 启动顺序：config → key → db+migrate → cred 自检 → web 装配 → Listen(127.0.0.1:8080)。
// 任一启动致命失败：os.Exit(非0)、不监听端口、stdout 打印可操作指引（fail-closed）。
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"oob-m1/internal/asset"
	"oob-m1/internal/audit"
	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/ipmi"
	"oob-m1/internal/pipeline"
	"oob-m1/internal/probe"
	"oob-m1/internal/profile"
	"oob-m1/internal/pxe"
	"oob-m1/internal/redfish"
	"oob-m1/internal/store"
	"oob-m1/internal/web"
)

type bundle struct {
	db      *sql.DB
	app     *web.App
	ipmi    *ipmi.Service
	redfish *redfish.Service
	pxe     *pxe.Service
	audit   *audit.Sink       // M5：审计写入唯一入口（defer 链优雅排空）
	pipe    *pipeline.Service // M5：批量编排进程内状态机（defer 链优雅停）
}

// startup 执行启动期全部自检；返回 tcode 供 main 打印 T-20/21/23/24/43。
// 失败时绝不监听端口、绝不删改任何密文。
func startup(cfg config.Config) (*bundle, string, error) {
	// ① 主密钥：env > keychain > ephemeral(受 A-02 约束) > fail-closed
	mk, err := cred.LoadMasterKey(cfg)
	if err != nil {
		return nil, "T-20", err
	}

	// ② 数据库：0600 / PRAGMA / user_version 0→1 迁移
	db, err := store.Open(cfg.DBPath)
	if err != nil {
		mk.Wipe()
		return nil, "T-23", err
	}
	if err := store.Migrate(db); err != nil {
		_ = db.Close()
		mk.Wipe()
		return nil, "T-24", err
	}

	// ③ 启动解密自检：取任一条历史密文走完整解密；失败拒绝启动（T-21）。
	//    开发态临时密钥在库中存在历史密文时必须拒绝启动（历史密文永久不可解）。
	cipher := cred.NewCipher(mk)
	enc, err := store.AnyPasswordEnc(db)
	if err != nil {
		_ = db.Close()
		mk.Wipe()
		return nil, "T-24", err
	}
	if enc != "" {
		if mk.Ephemeral {
			_ = db.Close()
			mk.Wipe()
			return nil, "T-21", errors.New("ephemeral key with historical credentials")
		}
		if err := cipher.VerifyEnvelope(enc); err != nil {
			_ = db.Close()
			mk.Wipe()
			return nil, "T-21", err
		}
	}

	// ④ Web 装配：CSRF token / embed 自检 / ParseFS 自检
	svc := asset.NewService(db, cipher)
	runner := probe.NewRunner(db)
	ipmiSvc := ipmi.NewService(db, cipher)
	redfishSvc := redfish.NewService(db, cipher)
	app, err := web.New(svc, runner, ipmiSvc, redfishSvc, Version)
	if err != nil {
		_ = db.Close()
		mk.Wipe()
		return nil, "T-43", err
	}

	// ⑤ M4 装机服务装配（DEC-M4-02：构造期零监听 / 默认停用 / 受 OOB_PXE_OPTIN 总闸）；
	// 经 web.App.SetPXE 注入，New 五参签名保持不变。LoadPXEConfig 返回可用配置，
	// 即便 HMAC 密钥非法也回落随机密钥，可安全忽略 err。
	pxeCfg, _ := pxe.LoadPXEConfig()
	pxeSvc := pxe.NewService(db, svc, ipmiSvc, redfishSvc, pxeCfg)
	// 阶段 1：准入清单落库后重启恢复（必须在 SetPXE / 启用服务之前，此时还没有监听）。
	// 恢复失败只记日志不阻断启动：宁可这一轮准入少几条，也不能让整个进程起不来。
	if restored, skipped, rerr := pxeSvc.RestoreTargets(); rerr != nil {
		slog.Warn("pxe targets restore failed", "err", rerr)
	} else if restored > 0 || skipped > 0 {
		slog.Info("pxe targets restored", "restored", restored, "skipped", skipped)
	}
	app.SetPXE(pxeSvc)

	// ⑤b 随包 GPL 引导二进制开箱就位：安装包旁的 gpl-assets/ 自动落盘并回填
	//     真实 SHA256，省掉现场「下载 4 个 + 上传 4 个 + 核对 4 个哈希」。
	//     缺目录 / 缺某个架构 / 现场已自行导入，都只跳过，绝不阻断启动。
	if exe, exeErr := os.Executable(); exeErr == nil {
		bundleDir := filepath.Join(filepath.Dir(exe), "gpl-assets")
		seeded, skipped := pxeSvc.SeedBundledGPLAssets(bundleDir)
		if seeded > 0 || skipped > 0 {
			slog.Info("bundled pxe assets seeded",
				"code", "OK-PXE-01", "action", "gpl-seed", "result", "ok",
				"seeded", seeded, "skipped", skipped)
		}
	}

	// ⑥ M5：审计 sink + 厂商 Profile 注册表（web.New 五参签名不变，经独立 setter 装配）。
	//    audit.Sink 复用 M1 单连接 DB，绝不切换 journal_mode / SetMaxOpenConns（DEC-M5-04）。
	auditSink := audit.New(db)
	app.SetAudit(auditSink)
	profileDir, _ := profile.LoadProfileConfig()
	profileReg := profile.New(profileDir)
	if err := profileReg.Load(); err != nil {
		// 加载失败不致命：回退空集合并告警（绝不加载/解密任何密文）。
		slog.Warn("profile registry load failed, using empty set",
			"code", "E-INTERNAL", "action", "profile-load", "result", "fail", "msg", err.Error())
	}
	app.SetProfileRegistry(profileReg)

	// 厂商驱动下载入口资料库：与 vendorprofiles.json 同目录的独立文件。
	driverReg := profile.NewDriverRegistry(profileDir)
	if err := driverReg.Load(); err != nil {
		slog.Warn("driver registry load failed, using empty set",
			"code", "E-INTERNAL", "action", "driver-load", "result", "fail", "msg", err.Error())
	}
	app.SetDriverRegistry(driverReg)

	// ⑦ M5：批量编排服务（DEC-M5-02）。复用已构造的 svc / ipmi / redfish / 审计 sink；
	//    默认 ItemRunner 映射 power-on/power-off/pxe-once/probe 到既有服务，绝不触碰凭据。
	pipeCfg, _ := pipeline.LoadPipelineConfig()
	pipeSvc := pipeline.NewService(db, svc, ipmiSvc, redfishSvc, pipeCfg, auditSink)
	app.SetPipeline(pipeSvc)

	// ⑧ Wave1：装机配置模板仓库（003_add_templates）。复用 M1 单连接 DB，
	//    与 audit.Sink 同口径，绝不切换 journal_mode / 不新开连接池。
	app.SetTemplates(store.NewTemplateRepo(db))

	// ⑨ 控制台认证（默认开启，OOB_AUTH=off 显式关闭）：
	//    口令来源 OOB_ADMIN_PASSWORD，否则首启生成 24 字节随机口令并落盘 0600。
	//    启用后同时把审计 actor 改为真实管理员，避免审计出现「未认证」假主体。
	authCfg, authErr := config.LoadAuth(cfg.DBPath)
	if authErr != nil {
		_ = db.Close()
		return nil, "T-25", authErr
	}
	if authCfg.Enabled {
		app.SetAuth(web.NewAuth(authCfg.Password))
		// actor_type 必须是 002 迁移 ck_audit_actor_type 的合法枚举
		// （unauthenticated-local/session/service/system）；用 "authenticated-admin"
		// 会让批量任务审计插入整批失败（CHECK constraint failed）。
		pipeSvc.SetActor("session", "local-admin")
		if authCfg.Generated {
			// 只打印文件路径，绝不打印口令本身。
			slog.Warn("console auth enabled with generated password",
				"code", "E-AUTH", "action", "auth-init", "result", "ok",
				"password_file", authCfg.PasswordFile)
		} else {
			slog.Info("console auth enabled from environment",
				"code", "E-AUTH", "action", "auth-init", "result", "ok")
		}
	} else {
		slog.Warn("console auth DISABLED by OOB_AUTH",
			"code", "E-AUTH", "action", "auth-init", "result", "warn")
	}

	return &bundle{db: db, app: app, ipmi: ipmiSvc, redfish: redfishSvc, pxe: pxeSvc, audit: auditSink, pipe: pipeSvc}, "", nil
}

func printFatal(tcode string) {
	// 只输出固定文案与操作指引，绝不含密钥 / DB 路径 / 堆栈 / 请求体。
	// web.StartupFatalText 已含「启动失败 [T-xx]：…」前缀，此处不再叠加。
	msg := web.StartupFatalText(tcode)
	guide := "指引：首次运行会在 exe 同目录自动生成 oob-m1.key（权限 0600）并复用，无需手动配置；" +
		"如需自定义可用 OOB_MASTER_KEY=Base64(32 字节随机值) 或 OOB_KEY_FILE=<路径> 覆盖；" +
		"OOB_ALLOW_EPHEMERAL_KEY=1 可强制临时密钥（重启即失效）。数据库与主密钥须配对回退。"
	fmt.Fprintln(os.Stdout, msg)
	fmt.Fprintln(os.Stdout, guide)
	// 让失败在「双击 exe」场景下也可见：写日志 + （有控制台时）弹窗。
	showFatalPopup("[" + tcode + "] " + msg + "\n" + guide)
}

func main() {
	// WinPE 内下载器子命令（见 fetch.go）：必须在任何 config/db 初始化之前分派，
	// 它在目标机内存盘里运行，没有任何服务端配置可用。
	if len(os.Args) > 1 && os.Args[1] == "fetch" {
		os.Exit(runFetch(os.Args[2:]))
	}
	// WinPE 内日志回传子命令（见 fetch.go 的 runPost）：同样必须在初始化之前分派。
	if len(os.Args) > 1 && os.Args[1] == "post" {
		os.Exit(runPost(os.Args[2:]))
	}
	// WinPE 内后台阶段探针（见 fetch.go 的 runWaitStage）：同样必须在初始化之前分派。
	if len(os.Args) > 1 && os.Args[1] == "waitstage" {
		os.Exit(runWaitStage(os.Args[2:]))
	}
	// WinPE 内网络就绪守卫（见 fetch.go 的 runNetReady）：同样必须在初始化之前分派。
	if len(os.Args) > 1 && os.Args[1] == "netready" {
		os.Exit(runNetReady(os.Args[2:]))
	}

	// 日志仅 stdout，单行结构化，不落盘。
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))

	checkOnly := flag.Bool("check", false, "预检模式：只做 config/key/db/embed 自检，不监听端口")
	flag.Parse()

	cfg, err := config.Load(*checkOnly)
	if err != nil {
		printFatal("T-23")
		os.Exit(1)
	}
	for _, w := range cfg.Warnings {
		slog.Warn("startup config", "code", "E-INTERNAL", "result", "warn", "msg", w)
	}

	b, tcode, err := startup(cfg)
	if err != nil {
		printFatal(tcode)
		os.Exit(1)
	}

	// 优雅退出顺序（架构 §8.3）：① pxe 数据面先停监听并逐字节清零 HMAC 密钥
	// ② ipmi 释放 SOL 会话 ③ db 最后关闭。三者均幂等。
	defer func() {
		if b == nil {
			return
		}
		b.pxe.Shutdown(context.Background())
		// M5：批量编排先停（取消进行中任务、停止发射审计），置于审计排空之前。
		if b.pipe != nil {
			b.pipe.Close()
		}
		// M5：审计 sink 优雅排空（有界等待），置于 db 关闭之前（DEC-M5-04）。
		if b.audit != nil {
			b.audit.Shutdown(context.Background())
		}
		b.ipmi.CloseAll()
		_ = b.db.Close()
	}()

	// 固定未认证警告（页面常驻警告条由前端 AppShell 承载）。
	fmt.Fprintln(os.Stdout, "未启用认证，仅限本机可信环境使用")
	fmt.Fprintln(os.Stdout, "监听地址：127.0.0.1:8080（仅本机回环，不可远程访问）")
	slog.Info("startup self-check passed", "code", "E-INTERNAL", "action", "startup", "result", "ok")

	// 演示态（临时密钥）经双击启动且无桌面服务语义时，自动打开本机浏览器到回环地址，
	// 让「双击即用」成立；真实主密钥部署（AllowEphemeral=false）不会触发。
	if cfg.AllowEphemeral {
		go func() {
			time.Sleep(300 * time.Millisecond)
			maybeOpenBrowser("http://127.0.0.1:8080")
		}()
	}

	if cfg.CheckOnly {
		fmt.Fprintln(os.Stdout, "预检通过：config / key / db / embed 均就绪（未监听端口）")
		b.pxe.Shutdown(context.Background())
		if b.pipe != nil {
			b.pipe.Close()
		}
		if b.audit != nil {
			b.audit.Shutdown(context.Background())
		}
		_ = b.db.Close()
		return
	}

	// 仅监听 127.0.0.1:8080；OOB_ADDR 冻结不可覆盖，禁止 0.0.0.0 / 反向代理。
	ln, err := net.Listen("tcp", config.Addr)
	if err != nil {
		printFatal("T-42")
		_ = b.db.Close()
		os.Exit(1)
	}
	defer func() { _ = ln.Close() }()

	srv := &http.Server{
		Handler:           b.app.Router(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	// 关闭工具（Ctrl+C / 关闭控制台窗口 / taskkill 非强制）走优雅收尾：Serve 返回
	// ErrServerClosed 后落到上面的 defer 链，其中 b.pxe.Shutdown 会清空 ③ 装机计划与
	// ④ 启动目标机（② 准入与模板保留）。强制杀进程无法钩住，此时计划会留在库里。
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-sigCtx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("server stopped", "code", "E-INTERNAL", "action", "serve", "result", "fail")
		_ = b.db.Close()
		os.Exit(1)
	}
}
