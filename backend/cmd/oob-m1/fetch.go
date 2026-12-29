// fetch 子命令：WinPE 内的下载器。
//
// 背景：Windows Server 2012 R2 的 boot.wim（WinPE）里既没有 PowerShell 也没有
// certutil，install.bat 无法在 PE 内自己完成 HTTP 下载。产品自身是纯 Go 静态
// 单二进制（无 CGO、无 VC 运行库依赖），能在 WinPE 6.3 上直接运行，于是把它作为
// 额外 initrd 注入 X:\Windows\System32\，用本子命令把 install.wim 拉到目标本地盘。
//
// 用法：oob-m1 fetch <url> <dst> [expectedBytes]
//   - 先写 <dst>.part，逐块打印进度，全部写完并校验字节数后才 rename 成 dst，
//     中途失败不会留下「看起来完整的）半截文件；
//   - expectedBytes 为 0/-1 时跳过字节数校验。
package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func runFetch(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: oob-m1 fetch <url> <dst> [expectedBytes]")
		return 2
	}
	url, dst := args[0], args[1]
	var want int64 = -1
	if len(args) > 2 {
		if n, err := strconv.ParseInt(args[2], 10, 64); err == nil && n > 0 {
			want = n
		}
	}

	// 大文件下载可能持续几十分钟（目标机磁盘 + 百兆网络），不设整体超时；
	// 只设建连与响应头上限，避免半途被整体 deadline 掐断。
	// 注意：不要把带 deadline 的 ctx 传给 Request —— 建连完成就 cancel 会连带
	// 取消 body 读取（实测在 40 KB 处报 "read failed: context canceled"）。
	tr := &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 2 * time.Minute,
		DialContext:           (&net.Dialer{Timeout: 60 * time.Second}).DialContext,
	}
	client := &http.Client{Transport: tr}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch: connect failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "fetch: HTTP %d\n", resp.StatusCode)
		return 1
	}

	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch: create %s: %v\n", tmp, err)
		return 1
	}
	var written int64
	buf := make([]byte, 1<<20)
	lastPrint := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(tmp)
				fmt.Fprintf(os.Stderr, "fetch: write failed: %v\n", werr)
				return 1
			}
			written += int64(n)
			if time.Since(lastPrint) >= 20*time.Second {
				lastPrint = time.Now()
				if want > 0 {
					fmt.Printf("fetch: %d%% (%d/%d bytes)\n", written*100/want, written, want)
				} else {
					fmt.Printf("fetch: %d bytes\n", written)
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(tmp)
			fmt.Fprintf(os.Stderr, "fetch: read failed after %d bytes: %v\n", written, rerr)
			return 1
		}
	}
	if err := f.Sync(); err != nil {
		fmt.Fprintf(os.Stderr, "fetch: sync failed: %v\n", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "fetch: close failed: %v\n", err)
		return 1
	}
	if want > 0 && written != want {
		os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "fetch: size mismatch: got %d want %d\n", written, want)
		return 1
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "fetch: rename failed: %v\n", err)
		return 1
	}
	fmt.Printf("fetch: done %d bytes -> %s\n", written, dst)
	return 0
}

// runPost 是 fetch 的配套子命令：把 WinPE 内的文件整份 POST 回装机服务
// （见 pxe/winpe_stage.go 的 /pxe/install/log）。用途：wpeinit.log 之类安装器
// 日志在 PE 里无法查看，失败时只能回传出来再看。
//
// 用法：oob-m1 post <url> <file>
//   - 文件不存在直接返回 2，调用方用 if exist 预判，不依赖错误文本；
//   - 只接受 2xx 为成功；响应体丢弃，不打印（PE 控制台会刷屏）。
func runPost(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: oob-m1 post <url> <file>")
		return 2
	}
	url, src := args[0], args[1]
	data, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "post: read %s: %v\n", src, err)
		return 2
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 2 * time.Minute,
		DialContext:           (&net.Dialer{Timeout: 60 * time.Second}).DialContext,
	}
	client := &http.Client{Transport: tr}
	resp, err := client.Post(url, "text/plain; charset=utf-8", strings.NewReader(string(data)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "post: connect failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		fmt.Fprintf(os.Stderr, "post: HTTP %d\n", resp.StatusCode)
		return 1
	}
	fmt.Printf("post: done %d bytes -> %s\n", len(data), url)
	return 0
}

// pollGetUntil 轮询 url 直到拿到 2xx，每 5 秒一次、单次 8 秒超时；成功时把响应体
// 拷到 saveTo（非空时）并返回 true。给 waitstage 与 netready 共用。
func pollGetUntil(url, saveTo string, maxWait time.Duration) bool {
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext:       (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}
	client := &http.Client{Transport: tr, Timeout: 8 * time.Second}
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				if saveTo != "" {
					data, rerr := io.ReadAll(resp.Body)
					resp.Body.Close()
					if rerr == nil {
						_ = os.WriteFile(saveTo, data, 0o644)
					}
				} else {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				return true
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		time.Sleep(5 * time.Second)
	}
	return false
}

// runNetReady 是「网络就绪守卫」：在后台 init 命令可能永不返回的前提下，由前台
// 用有上限的轮询判断网络到底通没通，并把探测响应落到 dst（供人工核对内容）。
//
// 用法：oob-m1 netready <probeURL> <dst> <maxSeconds>
func runNetReady(args []string) int {
	if len(args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: oob-m1 netready <probeURL> <dst> <maxSeconds>")
		return 2
	}
	sec, err := strconv.Atoi(args[2])
	if err != nil || sec <= 0 {
		fmt.Fprintln(os.Stderr, "netready: bad maxSeconds")
		return 2
	}
	if pollGetUntil(args[0], args[1], time.Duration(sec)*time.Second) {
		return 0
	}
	return 1
}

// runWaitStage 是「wpeinit 卡死取证」用的后台探针：在 wpeinit 之前由 start /b 拉起，
// 自己轮询 until 网络真的通（wpeinit 内部初始化网络栈后在后台跑），通了就打一次
// 阶段标记，并把那一刻的 wpeinit.log 回传。这样即使 wpeinit 永不返回，也能证明
// 「网络已就绪但 wpeinit 卡住」以及卡在哪个阶段。
//
// 用法：oob-m1 waitstage <stageURL> [<logURL> <logFile>]
//   - 静默运行（stdout 可能落在 WinPE 控制台上，不能污染装机输出）；
//   - 最多等 30 分钟，每 5 秒一次、单次 8 秒超时；成功返回 0，超时返回 1。
func runWaitStage(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: oob-m1 waitstage <stageURL> [<logURL> <logFile>]")
		return 2
	}
	stageURL := args[0]
	logURL, logFile := "", ""
	if len(args) >= 3 {
		logURL, logFile = args[1], args[2]
	}
	if !pollGetUntil(stageURL, "", 30*time.Minute) {
		return 1
	}
	if logURL != "" && logFile != "" {
		data, err := os.ReadFile(logFile)
		if err != nil {
			return 0
		}
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Post(logURL, "text/plain; charset=utf-8", strings.NewReader(string(data)))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}
	return 0
}
