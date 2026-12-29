package main

import (
	_ "embed"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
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

// locateDBs 依次在 exe 同目录、上级目录（最多 3 层）中查找数据库，并返回匹配的路径列表（最多 10 条）。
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

// printBanner 在命令行模式下打印启动信息。
func printBanner(info ServiceInfo) {
	url := fmt.Sprintf("http://127.0.0.1:%d/", info.Port)
	if info.Setup {
		url += "setup.html"
	}
	fmt.Println("========================================================")
	if info.Setup {
		fmt.Println("  殆知阁 · 古籍总览 — 数据库配置（Go 版）")
		fmt.Println("  " + url)
		fmt.Println("  请在浏览器中选择数据库文件")
	} else {
		fmt.Println("  殆知阁 · 古籍总览 已启动（Go 版）")
		fmt.Println("  " + url)
		hostDisplay := "仅本机"
		if info.Bind == "0.0.0.0" {
			hostDisplay = "本机及局域网"
		}
		fmt.Printf("  监听地址：%s  |  可用范围：%s\n", info.Bind, hostDisplay)
		if info.Bind == "0.0.0.0" {
			for _, ip := range localAddrs() {
				fmt.Printf("  局域网访问：http://%s:%d/\n", ip, info.Port)
			}
		}
		if info.Workers > 0 {
			fmt.Printf("  并发数：%d\n", info.Workers)
		}
		fmt.Println("  关闭此窗口或按 Ctrl+C 即可停止服务")
	}
	fmt.Println("========================================================")
}

// isExplorerLaunch 判断是否为“双击 exe”启动：此时控制台只属于本进程（从 cmd / bat 启动时至少还有父 shell）。
func isExplorerLaunch() bool {
	if len(os.Args) > 1 {
		return false
	}
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return true
	}
	var pids [8]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n <= 1
}

func main() {
	dir := exeDir()
	saved := LoadConfig(dir)

	port := flag.Int("port", saved.Port, "监听端口")
	bind := flag.String("bind", saved.Bind, "监听地址：0.0.0.0 允许局域网访问，127.0.0.1 仅本机")
	noBrowser := flag.Bool("no-browser", false, "不自动打开浏览器")
	dbFlag := flag.String("db", saved.DB, "指定 古籍总库.sqlite 的路径（默认在程序同目录及上级目录查找）")
	noBloom := flag.Bool("no-bloom", saved.NoBloom, "禁用三元组加速索引（降低约 120 MB 内存占用）")
	workers := flag.Int("workers", saved.Workers, "内部并发数（0=自动，64 位默认 12 上限 32 / 32 位默认 4 上限 8）")
	guiMode := flag.Bool("gui", false, "打开图形界面：可设置端口、并发数、数据库路径等（无参数双击 exe 时自动进入）")
	flag.Parse()

	if *guiMode || isExplorerLaunch() {
		runGUI(dir)
		return
	}

	cfg := Config{
		Port: *port, Bind: *bind, Workers: *workers, DB: *dbFlag,
		AutoBrowser: !*noBrowser, NoBloom: *noBloom,
	}
	svc := &Service{dir: dir}
	if err := svc.Start(cfg, true); err != nil {
		fmt.Printf("%v\n", err)
		os.Exit(1)
	}
	info := svc.Info()
	printBanner(info)
	if cfg.AutoBrowser {
		url := fmt.Sprintf("http://127.0.0.1:%d/", info.Port)
		if info.Setup {
			url += "setup.html"
		}
		openBrowser(url)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
	fmt.Println("\n正在停止服务…")
	svc.Stop()
}
