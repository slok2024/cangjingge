package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Config 是保存在程序同目录 config.json 中的用户设置（图形界面与命令行共用）。
type Config struct {
	Port        int    `json:"port"`
	Workers     int    `json:"workers"`
	Bind        string `json:"bind"`
	DB          string `json:"db"`
	AutoBrowser bool   `json:"auto_browser"`
	NoBloom     bool   `json:"no_bloom"`
}

// DefaultConfig 返回出厂设置：默认端口 8765、允许局域网访问、并发数自动。
func DefaultConfig() Config {
	return Config{Port: 8765, Workers: 0, Bind: "0.0.0.0", DB: "", AutoBrowser: true, NoBloom: false}
}

func configPath(dir string) string { return filepath.Join(dir, "config.json") }

// LoadConfig 读取 config.json；不存在或损坏时回退到出厂设置。
func LoadConfig(dir string) Config {
	c := DefaultConfig()
	if b, err := os.ReadFile(configPath(dir)); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if c.Port < 1 || c.Port > 65535 {
		c.Port = 8765
	}
	if c.Bind != "0.0.0.0" && c.Bind != "127.0.0.1" {
		c.Bind = "0.0.0.0"
	}
	if c.Workers < 0 {
		c.Workers = 0
	}
	return c
}

// SaveConfig 把设置写入程序同目录的 config.json。
func SaveConfig(dir string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(configPath(dir), append(b, '\n'), 0o644)
}

// Service 管理一个可反复启动/停止的服务实例，供命令行与图形界面共用。
type Service struct {
	mu       sync.Mutex
	dir      string
	srv      *http.Server
	ln       net.Listener
	store    *Store
	app      *App
	port     int
	bind     string
	dbPath   string
	workers  int
	elapsed  time.Duration
	fallback bool
	setup    bool
}

// ServiceInfo 是服务当前状态的快照。
type ServiceInfo struct {
	Running  bool
	Setup    bool
	Port     int
	Bind     string
	DBPath   string
	Books    int
	Chars    int64
	Bytes    int64
	Elapsed  time.Duration
	Workers  int
	Fallback bool
}

// Info 返回服务状态快照（不阻塞加载过程）。
func (s *Service) Info() ServiceInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	info := ServiceInfo{
		Running: s.srv != nil, Setup: s.setup, Port: s.port, Bind: s.bind,
		DBPath: s.dbPath, Workers: s.workers, Elapsed: s.elapsed, Fallback: s.fallback,
	}
	if s.store != nil {
		info.Books = s.store.Stats.TotalBooks
		info.Chars = s.store.Stats.TotalChars
		info.Bytes = s.store.Stats.TotalBytes
		info.Workers = s.store.Workers
	}
	return info
}

// Start 按配置启动服务。若数据库缺失且 cfg.SetupIfMissing 为真则进入配置模式（仅提供选择数据库的页面）。
func (s *Service) Start(cfg Config, setupIfMissing bool) error {
	s.mu.Lock()
	if s.srv != nil {
		s.mu.Unlock()
		return fmt.Errorf("服务已经在运行，请先停止")
	}
	s.mu.Unlock()

	dbPath := strings.TrimSpace(cfg.DB)
	if dbPath == "" {
		if cands := locateDBs(s.dir); len(cands) > 0 {
			dbPath = cands[0]
		}
	}

	var store *Store
	var app *App
	if dbPath == "" && setupIfMissing {
		app = NewApp(nil, embeddedHTML, embeddedSetup, "")
	} else {
		if dbPath == "" {
			return fmt.Errorf("未找到数据库：请在「数据库」中填写 古籍总库.sqlite 的完整路径")
		}
		if st, err := os.Stat(dbPath); err != nil || st.IsDir() {
			return fmt.Errorf("数据库文件不存在：%s", dbPath)
		}
		fmt.Printf("正在载入古籍目录与索引：%s\n", dbPath)
		st0 := time.Now()
		var err error
		store, err = OpenStore(dbPath, cfg.NoBloom, cfg.Workers)
		if err != nil {
			return fmt.Errorf("载入数据库失败：%v", err)
		}
		html := embeddedHTML
		extHTML := filepath.Join(filepath.Dir(dbPath), "古籍总览.html")
		if b, err := os.ReadFile(extHTML); err == nil && len(b) > 4096 {
			html = b
		}
		app = NewApp(store, html, embeddedSetup, dbPath)
		fmt.Printf("已载入 %s 部典籍 / %.2f 亿字 / %.2f GB（耗时 %.2fs，并发 %d）\n",
			commas(int64(store.Stats.TotalBooks)), float64(store.Stats.TotalChars)/1e8,
			float64(store.Stats.TotalBytes)/(1024*1024*1024), time.Since(st0).Seconds(), store.Workers)
	}
	app.noBloom = cfg.NoBloom
	app.workers = cfg.Workers
	app.exeDir = s.dir

	bindAddr := cfg.Bind
	if bindAddr != "127.0.0.1" && bindAddr != "0.0.0.0" {
		bindAddr = "0.0.0.0"
	}
	startPort := cfg.Port
	if startPort < 1 || startPort > 65535 {
		startPort = 8765
	}
	portNum := findFreePort(bindAddr, startPort, 40)
	fallback := portNum != startPort
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", bindAddr, portNum))
	if err != nil {
		if store != nil {
			store.Close()
		}
		return fmt.Errorf("端口监听失败：%v", err)
	}
	srv := &http.Server{Handler: app, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}

	s.mu.Lock()
	s.srv, s.ln, s.store, s.app = srv, ln, store, app
	s.port, s.bind, s.dbPath, s.workers, s.fallback = portNum, bindAddr, dbPath, cfg.Workers, fallback
	s.setup = store == nil
	s.elapsed = 0
	s.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

// Stop 停止服务并释放数据库连接。
func (s *Service) Stop() {
	s.mu.Lock()
	srv, store := s.srv, s.store
	s.srv, s.ln, s.store, s.app = nil, nil, nil, nil
	s.setup = false
	s.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if store != nil {
		store.Close()
	}
}

// localAddrs 返回本机的局域网 IPv4 地址（用于界面展示，方便其他设备访问）。
func localAddrs() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	seen := map[string]bool{}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			ip := ip4.String()
			if !seen[ip] {
				seen[ip] = true
				out = append(out, ip)
			}
		}
	}
	return out
}
