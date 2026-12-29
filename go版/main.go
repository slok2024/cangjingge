package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

//go:embed web/index.html
var embeddedHTML []byte

//go:embed web/setup.html
var embeddedSetup []byte

func exeDir() string {
	p, err := os.Executable()
	if err != nil {
		if wd, e := os.Getwd(); e == nil {
			return wd
		}
		return "."
	}
	if rp, err := filepath.EvalSymlinks(p); err == nil {
		p = rp
	}
	return filepath.Dir(p)
}

func findFreePort(host string, start int, tries int) int {
	for port := start; port < start+tries; port++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, port))
		if err == nil {
			ln.Close()
			return port
		}
	}
	return start
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

// locateDB 依次在 exe 同目录、上级目录（最多 3 层）中查找数据库，并返回匹配的路径列表（最多 10 条）。
func locateDBs(dir string) []string {
	const name = "古籍总库.sqlite"
	var out []string
	d := dir
	for i := 0; i < 4; i++ {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out = append(out, p)
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return out
}

// scanSQLiteFiles 在启动目录及其上级中扫描所有 .sqlite 文件，供配置页面列出。
func scanSQLiteFiles(dir string) []map[string]any {
	var out []map[string]any
	seen := map[string]bool{}
	d := dir
	for i := 0; i < 4; i++ {
		entries, err := os.ReadDir(d)
		if err != nil {
			break
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			n := e.Name()
			if !strings.HasSuffix(strings.ToLower(n), ".sqlite") {
				continue
			}
			fp := filepath.Join(d, n)
			if seen[fp] {
				continue
			}
			seen[fp] = true
			info, err := e.Info()
			if err != nil {
				continue
			}
			m := map[string]any{
				"path":    fp,
				"size_mb": float64(info.Size()) / (1024 * 1024),
			}
			if n == "古籍总库.sqlite" {
				m["type"] = "古籍总库"
			} else {
				m["type"] = "SQLite 数据库"
			}
			out = append(out, m)
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return out
}

func main() {
	port := flag.Int("port", 8765, "监听端口")
	bind := flag.String("bind", "0.0.0.0", "监听地址：0.0.0.0 允许局域网访问，127.0.0.1 仅本机")
	noBrowser := flag.Bool("no-browser", false, "不自动打开浏览器")
	dbFlag := flag.String("db", "", "指定 古籍总库.sqlite 的路径（默认在程序同目录及上级目录查找）")
	noBloom := flag.Bool("no-bloom", false, "禁用三元组加速索引（降低约 120 MB 内存占用）")
	flag.Parse()

	dir := exeDir()
	dbPath := *dbFlag
	if dbPath == "" {
		candidates := locateDBs(dir)
		if len(candidates) > 0 {
			dbPath = candidates[0]
		}
	}

	if dbPath == "" {
		// 未找到数据库 → 直接进入配置模式：以最小模式启动，供用户选择数据库
		fmt.Printf("未找到 古籍总库.sqlite（已查找 %s 及其上级目录）。\n进入数据库配置模式…\n", dir)
		runSetupMode(dir, *bind, *port, *noBrowser, *noBloom)
		return
	}

	runNormalMode(dir, dbPath, *bind, *port, *noBrowser, *noBloom)
}

func runNormalMode(dir, dbPath, bindAddr string, startPort int, noBrowser, noBloom bool) {
	portNum := findFreePort(bindAddr, startPort, 40)

	t0 := time.Now()
	fmt.Println("正在载入古籍目录与索引…")
	store, err := OpenStore(dbPath, noBloom)
	if err != nil {
		fmt.Printf("载入数据库失败：%v\n", err)
		os.Exit(1)
	}

	html := embeddedHTML
	extHTML := filepath.Join(filepath.Dir(dbPath), "古籍总览.html")
	if b, err := os.ReadFile(extHTML); err == nil && len(b) > 4096 {
		html = b
	}

	fmt.Printf("已载入 %s 部典籍 / %.2f 亿字 / %.2f GB（耗时 %.2fs，并发 %d）\n",
		commas(int64(store.Stats.TotalBooks)), float64(store.Stats.TotalChars)/1e8,
		float64(store.Stats.TotalBytes)/(1024*1024*1024), time.Since(t0).Seconds(), store.Workers)

	app := NewApp(store, html, embeddedSetup, dbPath)

	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", bindAddr, portNum),
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		fmt.Printf("端口监听失败：%v\n", err)
		store.Close()
		os.Exit(1)
	}

	hostDisplay := "本机"
	if bindAddr == "0.0.0.0" {
		hostDisplay = "本机及局域网"
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/", portNum)
	fmt.Println("========================================================")
	fmt.Println("  殆知阁 · 古籍总览 已启动（Go 版）")
	fmt.Println("  " + url)
	fmt.Printf("  监听地址：%s  |  可用范围：%s\n", bindAddr, hostDisplay)
	fmt.Println("  关闭此窗口或按 Ctrl+C 即可停止服务")
	fmt.Println("========================================================")

	if !noBrowser {
		go func() {
			time.Sleep(700 * time.Millisecond)
			openBrowser(url)
		}()
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		fmt.Println("\n正在停止服务…")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Printf("服务异常退出：%v\n", err)
		os.Exit(1)
	}
	store.Close()
}

// runSetupMode 以最小模式启动（不加载数据库），提供配置页面让用户选择数据库。
func runSetupMode(dir, bindAddr string, startPort int, noBrowser, noBloom bool) {
	portNum := findFreePort(bindAddr, startPort, 40)

	app := NewApp(nil, embeddedHTML, embeddedSetup, "")

	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", bindAddr, portNum),
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		fmt.Printf("端口监听失败：%v\n", err)
		os.Exit(1)
	}

	url := fmt.Sprintf("http://127.0.0.1:%d/setup.html", portNum)
	fmt.Println("========================================================")
	fmt.Println("  殆知阁 · 古籍总览 — 数据库配置")
	fmt.Println("  " + url)
	fmt.Println("  请在浏览器中选择数据库文件")
	fmt.Println("========================================================")

	if !noBrowser {
		go func() {
			time.Sleep(700 * time.Millisecond)
			openBrowser(url)
		}()
	}

	// 存储 noBloom 供后续热加载使用（通过闭包传给 loadStore）
	// 简化实现：在 App 上记录
	app.noBloom = noBloom
	app.exeDir = dir

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		fmt.Println("\n正在停止服务…")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Printf("服务异常退出：%v\n", err)
		os.Exit(1)
	}
}