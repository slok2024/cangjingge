package main

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// 这是 Go 版的图形界面：使用 Win32 API 直接绘制一个简单的控制窗口
// （不引入任何第三方 GUI 依赖），可设置端口、并发数、数据库路径等并一键启停服务。

var (
	guiUser32   = syscall.NewLazyDLL("user32.dll")
	guiKernel32 = syscall.NewLazyDLL("kernel32.dll")
	guiGdi32    = syscall.NewLazyDLL("gdi32.dll")
	guiComdlg32 = syscall.NewLazyDLL("comdlg32.dll")

	procRegisterClassExW      = guiUser32.NewProc("RegisterClassExW")
	procCreateWindowExW       = guiUser32.NewProc("CreateWindowExW")
	procDestroyWindow         = guiUser32.NewProc("DestroyWindow")
	procDefWindowProcW        = guiUser32.NewProc("DefWindowProcW")
	procGetMessageW           = guiUser32.NewProc("GetMessageW")
	procTranslateMessage      = guiUser32.NewProc("TranslateMessage")
	procDispatchMessageW      = guiUser32.NewProc("DispatchMessageW")
	procPostQuitMessage       = guiUser32.NewProc("PostQuitMessage")
	procSendMessageW          = guiUser32.NewProc("SendMessageW")
	procSetWindowTextW        = guiUser32.NewProc("SetWindowTextW")
	procGetWindowTextW        = guiUser32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW  = guiUser32.NewProc("GetWindowTextLengthW")
	procEnableWindow          = guiUser32.NewProc("EnableWindow")
	procShowWindow            = guiUser32.NewProc("ShowWindow")
	procUpdateWindow          = guiUser32.NewProc("UpdateWindow")
	procSetTimer              = guiUser32.NewProc("SetTimer")
	procMessageBoxW           = guiUser32.NewProc("MessageBoxW")
	procLoadCursorW           = guiUser32.NewProc("LoadCursorW")
	procSetProcessDPIAware    = guiUser32.NewProc("SetProcessDPIAware")
	procAdjustWindowRectEx    = guiUser32.NewProc("AdjustWindowRectEx")
	procGetConsoleWindow      = guiKernel32.NewProc("GetConsoleWindow")
	procGetConsoleProcessList = guiKernel32.NewProc("GetConsoleProcessList")
	procGetModuleHandleW      = guiKernel32.NewProc("GetModuleHandleW")
	procGetStockObject        = guiGdi32.NewProc("GetStockObject")
	procGetOpenFileNameW      = guiComdlg32.NewProc("GetOpenFileNameW")
	procLoadIconW             = guiUser32.NewProc("LoadIconW")
)

const (
	guiWSChild       = 0x40000000
	guiWSVisible     = 0x10000000
	guiWSBorder      = 0x00800000
	guiWSTabStop     = 0x00010000
	guiWSCaption     = 0x00C00000
	guiWSSysMenu     = 0x00080000
	guiWSMinimizeBox = 0x00020000

	guiESAutoHScroll = 0x0080
	guiBSAutoCheck   = 0x0003
	guiBSDefPush     = 0x0000

	guiWMCommand = 0x0111
	guiWMTimer   = 0x0113
	guiWMClose   = 0x0010
	guiWMDestroy = 0x0002
	guiWMSetFont = 0x0030
	guiWMSetIcon = 0x0080

	guiBMGetCheck = 0x00F0
	guiBMSetCheck = 0x00F1

	guiMBOK              = 0x00000000
	guiMBOKCancel        = 0x00000001
	guiMBICONError       = 0x00000010
	guiMBICONQuestion    = 0x00000020
	guiMBICONWarning     = 0x00000030
	guiMBICONInformation = 0x00000040

	guiOFNFileMustExist = 0x00001000
	guiOFNPathMustExist = 0x00000800
	guiOFNNoChangeDir   = 0x00000008
	guiOFNExplorer      = 0x00080000
)

// 控件编号
const (
	ctlDB uint32 = 1001 + iota
	ctlPort
	ctlWorkers
	ctlLAN
	ctlBrow
	ctlNoBloom
	ctlStart
	ctlStop
	ctlOpen
	ctlSave
	ctlBrowse
	ctlScan
	ctlState
	ctlDetail
)

type guiWndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type guiOpenFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

type guiApp struct {
	dir  string
	svc  *Service
	hwnd uintptr

	edDB       uintptr
	edPort     uintptr
	edWorkers  uintptr
	chkLAN     uintptr
	chkBrow    uintptr
	chkNoBloom uintptr
	btnStart   uintptr
	btnStop    uintptr
	btnOpen    uintptr
	btnSave    uintptr
	btnBrowse  uintptr
	btnScan    uintptr
	lblState   uintptr
	lblDetail  uintptr

	lastState   string
	lastDetail  string
	lastRunning bool
}

var theGUI *guiApp

// runGUI 打开图形界面控制台并进入消息循环。
func runGUI(dir string) {
	runtime.LockOSThread()
	procSetProcessDPIAware.Call()
	hideOwnConsole()
	g := &guiApp{dir: dir, svc: &Service{dir: dir}}
	theGUI = g
	cfg := LoadConfig(dir)
	if cfg.DB == "" {
		if cands := locateDBs(dir); len(cands) > 0 {
			cfg.DB = cands[0]
		}
	}
	g.build(cfg)
	g.loop()
	g.svc.Stop()
}

// hideOwnConsole 仅在控制台窗口为本进程独占时隐藏它（双击 exe 时会出现一个多余的黑窗口）。
func hideOwnConsole() {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return
	}
	var pids [8]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if n <= 1 {
		procShowWindow.Call(hwnd, 0)
	}
}

func (g *guiApp) build(cfg Config) {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("CangjinggeGuiWindow")
	cursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW
	icon, _, _ := procLoadIconW.Call(hInst, 1)     // 资源 ID 1：嵌入的 123.ico
	wc := guiWndClassExW{
		cbSize:        uint32(unsafe.Sizeof(guiWndClassExW{})),
		style:         0x0003, // CS_HREDRAW | CS_VREDRAW
		lpfnWndProc:   syscall.NewCallback(guiWindowProc),
		hInstance:     hInst,
		hIcon:         icon,
		hCursor:       cursor,
		hbrBackground: 16, // COLOR_BTNFACE + 1
		lpszClassName: className,
		hIconSm:       icon,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	const clientW, clientH = 680, 388
	style := uint32(guiWSCaption | guiWSSysMenu | guiWSMinimizeBox)
	rc := [4]int32{0, 0, clientW, clientH}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&rc)), uintptr(style), 0, 0)
	ww := int(rc[2] - rc[0])
	wh := int(rc[3] - rc[1])
	title, _ := syscall.UTF16PtrFromString("古籍总览 · 服务控制台（Go 版）")
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		uintptr(style),
		0x80000000, // CW_USEDEFAULT
		0x80000000,
		uintptr(ww), uintptr(wh),
		0, 0, hInst, 0,
	)
	g.hwnd = hwnd
	if hwnd == 0 {
		procMessageBoxW.Call(0, uintptr(unsafe.Pointer(mustUTF16("窗口创建失败"))), uintptr(unsafe.Pointer(mustUTF16("古籍总览"))), guiMBOK|guiMBICONError)
		os.Exit(1)
	}
	if icon != 0 {
		procSendMessageW.Call(hwnd, guiWMSetIcon, 0, icon) // ICON_BIG
		procSendMessageW.Call(hwnd, guiWMSetIcon, 1, icon) // ICON_SMALL
	}

	editStyle := uint32(guiWSChild | guiWSVisible | guiWSBorder | guiESAutoHScroll)
	checkStyle := uint32(guiWSChild | guiWSVisible | guiWSTabStop | guiBSAutoCheck)
	btnStyle := uint32(guiWSChild | guiWSVisible | guiWSTabStop | guiBSDefPush)
	statStyle := uint32(guiWSChild | guiWSVisible)

	g.ctl("STATIC", "数据库文件：", statStyle, 16, 16, 78, 22, 0)
	g.edDB = g.ctl("EDIT", cfg.DB, editStyle, 98, 12, 400, 26, ctlDB)
	g.btnBrowse = g.ctl("BUTTON", "浏览…", btnStyle, 506, 12, 72, 28, ctlBrowse)
	g.btnScan = g.ctl("BUTTON", "自动查找", btnStyle, 586, 12, 78, 28, ctlScan)

	g.ctl("STATIC", "监听端口：", statStyle, 16, 52, 78, 22, 0)
	g.edPort = g.ctl("EDIT", strconv.Itoa(cfg.Port), editStyle, 98, 48, 72, 26, ctlPort)
	g.ctl("STATIC", "并发数（0=自动）：", statStyle, 186, 52, 164, 22, 0)
	g.edWorkers = g.ctl("EDIT", strconv.Itoa(cfg.Workers), editStyle, 352, 48, 60, 26, ctlWorkers)
	g.ctl("STATIC", "0 = 自动（按 CPU 核数）", statStyle, 424, 52, 236, 22, 0)

	g.chkLAN = g.ctl("BUTTON", "允许局域网访问（0.0.0.0）", checkStyle, 98, 84, 240, 24, ctlLAN)
	g.chkBrow = g.ctl("BUTTON", "启动后自动打开浏览器", checkStyle, 344, 84, 172, 24, ctlBrow)
	g.chkNoBloom = g.ctl("BUTTON", "禁用加速索引", checkStyle, 522, 84, 132, 24, ctlNoBloom)

	g.btnStart = g.ctl("BUTTON", "启动服务", btnStyle, 98, 116, 108, 32, ctlStart)
	g.btnStop = g.ctl("BUTTON", "停止服务", btnStyle, 214, 116, 108, 32, ctlStop)
	g.btnOpen = g.ctl("BUTTON", "打开页面", btnStyle, 330, 116, 108, 32, ctlOpen)
	g.btnSave = g.ctl("BUTTON", "保存设置", btnStyle, 446, 116, 108, 32, ctlSave)

	g.lblState = g.ctl("STATIC", "", statStyle, 16, 158, 648, 24, ctlState)
	g.lblDetail = g.ctl("STATIC", "", statStyle, 16, 188, 648, 180, ctlDetail)

	g.setChecked(g.chkLAN, cfg.Bind == "0.0.0.0")
	g.setChecked(g.chkBrow, cfg.AutoBrowser)
	g.setChecked(g.chkNoBloom, cfg.NoBloom)

	procSetTimer.Call(hwnd, 1, 400, 0)
	procShowWindow.Call(hwnd, 5)
	procUpdateWindow.Call(hwnd)
	g.refresh()
}

func (g *guiApp) loop() {
	var msg [128]byte
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg[0])))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg[0])))
	}
}

func guiWindowProc(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
	g := theGUI
	switch msg {
	case guiWMCommand:
		if g != nil {
			id := uint32(wparam & 0xFFFF)
			code := uint32((wparam >> 16) & 0xFFFF)
			if code == 0 { // BN_CLICKED
				g.onCommand(id)
			}
		}
		return 0
	case guiWMTimer:
		if g != nil {
			g.refresh()
		}
		return 0
	case guiWMClose:
		if g != nil {
			if g.svc.Info().Running {
				if guiMsgBox(hwnd, "服务正在运行，关闭窗口将停止服务。\n确定要退出吗？", "古籍总览", guiMBOKCancel|guiMBICONQuestion) != 1 {
					return 0
				}
			}
			procDestroyWindow.Call(hwnd)
		}
		return 0
	case guiWMDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wparam, lparam)
	return r
}

func (g *guiApp) onCommand(id uint32) {
	switch id {
	case ctlStart:
		g.onStart()
	case ctlStop:
		g.onStop()
	case ctlOpen:
		g.onOpen()
	case ctlSave:
		g.onSave()
	case ctlBrowse:
		g.browse()
	case ctlScan:
		g.onScan()
	}
}

func (g *guiApp) ctl(class, text string, style uint32, x, y, w, h int, id uint32) uintptr {
	cls, _ := syscall.UTF16PtrFromString(class)
	txt, _ := syscall.UTF16PtrFromString(text)
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(cls)),
		uintptr(unsafe.Pointer(txt)),
		uintptr(style),
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		g.hwnd,
		uintptr(id),
		0,
		0,
	)
	if hwnd != 0 {
		font, _, _ := procGetStockObject.Call(17) // DEFAULT_GUI_FONT
		if font != 0 {
			procSendMessageW.Call(hwnd, guiWMSetFont, font, 1)
		}
	}
	return hwnd
}

func (g *guiApp) text(h uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(h)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, int(n)+2)
	procGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf)
}

func (g *guiApp) setText(h uintptr, s string) {
	p, _ := syscall.UTF16PtrFromString(s)
	procSetWindowTextW.Call(h, uintptr(unsafe.Pointer(p)))
}

func (g *guiApp) checked(h uintptr) bool {
	r, _, _ := procSendMessageW.Call(h, guiBMGetCheck, 0, 0)
	return r == 1
}

func (g *guiApp) setChecked(h uintptr, on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	procSendMessageW.Call(h, guiBMSetCheck, v, 0)
}

func (g *guiApp) enable(h uintptr, on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	procEnableWindow.Call(h, v)
}

func mustUTF16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func guiMsgBox(owner uintptr, text, title string, flags uint32) int {
	t, _ := syscall.UTF16PtrFromString(text)
	tt, _ := syscall.UTF16PtrFromString(title)
	r, _, _ := procMessageBoxW.Call(owner, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(tt)), uintptr(flags))
	return int(r)
}

func (g *guiApp) setStateText(s string) {
	if s == g.lastState {
		return
	}
	g.lastState = s
	g.setText(g.lblState, s)
}

func (g *guiApp) setDetailText(s string) {
	if s == g.lastDetail {
		return
	}
	g.lastDetail = s
	g.setText(g.lblDetail, strings.ReplaceAll(s, "\n", "\r\n"))
}

func (g *guiApp) readForm() (Config, error) {
	port, err := strconv.Atoi(strings.TrimSpace(g.text(g.edPort)))
	if err != nil || port < 1 || port > 65535 {
		return Config{}, fmt.Errorf("端口必须是 1～65535 之间的整数。")
	}
	workers := 0
	if ws := strings.TrimSpace(g.text(g.edWorkers)); ws != "" {
		workers, err = strconv.Atoi(ws)
		if err != nil || workers < 0 || workers > 32 {
			return Config{}, fmt.Errorf("并发数必须是 0～32 之间的整数（0 表示自动）。")
		}
	}
	bind := "127.0.0.1"
	if g.checked(g.chkLAN) {
		bind = "0.0.0.0"
	}
	return Config{
		Port: port, Workers: workers, Bind: bind,
		DB:          strings.TrimSpace(g.text(g.edDB)),
		AutoBrowser: g.checked(g.chkBrow),
		NoBloom:     g.checked(g.chkNoBloom),
	}, nil
}

func (g *guiApp) onStart() {
	if g.svc.Info().Running {
		return
	}
	cfg, err := g.readForm()
	if err != nil {
		guiMsgBox(g.hwnd, err.Error(), "启动服务", guiMBOK|guiMBICONWarning)
		return
	}
	if cfg.DB == "" {
		if cands := locateDBs(g.dir); len(cands) > 0 {
			cfg.DB = cands[0]
			g.setText(g.edDB, cfg.DB)
		}
	}
	if cfg.DB == "" {
		guiMsgBox(g.hwnd, "未找到 古籍总库.sqlite。\n请点击「浏览…」选择数据库文件，或先点「自动查找」。", "启动服务", guiMBOK|guiMBICONWarning)
		return
	}
	if st, err := os.Stat(cfg.DB); err != nil || st.IsDir() {
		guiMsgBox(g.hwnd, "数据库文件不存在：\n"+cfg.DB, "启动服务", guiMBOK|guiMBICONError)
		return
	}
	g.setStateText("● 正在载入数据库…")
	g.setDetailText("正在读取书目索引，请稍候（大库首次载入约需数秒）。")
	procUpdateWindow.Call(g.hwnd)

	if err := g.svc.Start(cfg, false); err != nil {
		guiMsgBox(g.hwnd, "启动失败：\n"+err.Error(), "启动服务", guiMBOK|guiMBICONError)
		g.lastState, g.lastDetail = "", ""
		g.refresh()
		return
	}
	_ = SaveConfig(g.dir, cfg)
	info := g.svc.Info()
	g.lastState, g.lastDetail = "", ""
	g.refresh()
	if cfg.AutoBrowser {
		openBrowser(fmt.Sprintf("http://127.0.0.1:%d/", info.Port))
	}
}

func (g *guiApp) onStop() {
	g.svc.Stop()
	g.refresh()
}

func (g *guiApp) onOpen() {
	info := g.svc.Info()
	if !info.Running {
		return
	}
	u := fmt.Sprintf("http://127.0.0.1:%d/", info.Port)
	if info.Setup {
		u += "setup.html"
	}
	openBrowser(u)
}

func (g *guiApp) onSave() {
	cfg, err := g.readForm()
	if err != nil {
		guiMsgBox(g.hwnd, err.Error(), "保存设置", guiMBOK|guiMBICONWarning)
		return
	}
	if err := SaveConfig(g.dir, cfg); err != nil {
		guiMsgBox(g.hwnd, "保存失败："+err.Error(), "保存设置", guiMBOK|guiMBICONError)
		return
	}
	guiMsgBox(g.hwnd, "设置已保存到程序目录的 config.json，下次启动自动生效。", "保存设置", guiMBOK|guiMBICONInformation)
}

func (g *guiApp) onScan() {
	cands := locateDBs(g.dir)
	if len(cands) == 0 {
		guiMsgBox(g.hwnd, "在程序目录及其上级目录中没有找到 古籍总库.sqlite。\n请点击「浏览…」手动选择数据库文件。", "自动查找", guiMBOK|guiMBICONInformation)
		return
	}
	g.setText(g.edDB, cands[0])
}

func (g *guiApp) browse() {
	buf := make([]uint16, 1024)
	if cur := strings.TrimSpace(g.text(g.edDB)); cur != "" {
		u := utf16.Encode([]rune(cur))
		if len(u) < len(buf)-1 {
			copy(buf, u)
		}
	}
	filter := append(utf16.Encode([]rune("SQLite 数据库 (*.sqlite)\x00*.sqlite\x00所有文件 (*.*)\x00*.*")), 0, 0)
	title := append(utf16.Encode([]rune("选择 古籍总库.sqlite")), 0)
	ofn := guiOpenFileNameW{
		lStructSize:   uint32(unsafe.Sizeof(guiOpenFileNameW{})),
		hwndOwner:     g.hwnd,
		lpstrFilter:   &filter[0],
		nFilterIndex:  1,
		lpstrFile:     &buf[0],
		nMaxFile:      uint32(len(buf)),
		lpstrTitle:    &title[0],
		flags:         guiOFNFileMustExist | guiOFNPathMustExist | guiOFNNoChangeDir | guiOFNExplorer,
	}
	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	runtime.KeepAlive(buf)
	runtime.KeepAlive(filter)
	runtime.KeepAlive(title)
	if r == 0 {
		return
	}
	if p := syscall.UTF16ToString(buf); p != "" {
		g.setText(g.edDB, p)
	}
}

func (g *guiApp) refresh() {
	info := g.svc.Info()
	running := info.Running
	if running != g.lastRunning {
		g.lastRunning = running
		g.enable(g.btnStart, !running)
		g.enable(g.btnStop, running)
		g.enable(g.btnOpen, running)
	}
	var b strings.Builder
	var state string
	if !running {
		state = "● 已停止"
		b.WriteString("点击「启动服务」开始提供检索服务。\n")
		b.WriteString("数据库可点「自动查找」或「浏览…」指定 古籍总库.sqlite。\n")
		b.WriteString("点「保存设置」写入 config.json，下次启动自动沿用。")
	} else if info.Setup {
		state = "● 运行中（数据库配置模式）"
		fmt.Fprintf(&b, "请在浏览器中打开配置页面，选择 古籍总库.sqlite 的位置：\n")
		fmt.Fprintf(&b, "   http://127.0.0.1:%d/setup.html\n", info.Port)
		b.WriteString("（加载成功后首页即可正常检索）")
	} else {
		state = "● 服务运行中"
		fmt.Fprintf(&b, "本机访问：http://127.0.0.1:%d/\n", info.Port)
		if info.Bind == "0.0.0.0" {
			ips := localAddrs()
			for _, ip := range ips {
				fmt.Fprintf(&b, "局域网访问：http://%s:%d/\n", ip, info.Port)
			}
			if len(ips) == 0 {
				b.WriteString("局域网访问：未检测到可用的局域网 IP\n")
			}
		} else {
			b.WriteString("访问范围：仅本机（勾选「允许局域网访问」可供其他设备连接）\n")
		}
		fmt.Fprintf(&b, "书目：%s 部 / %.2f 亿字 / %.2f GB\n", commas(int64(info.Books)), float64(info.Chars)/1e8, float64(info.Bytes)/(1024*1024*1024))
		fmt.Fprintf(&b, "并发数：%d\n", info.Workers)
		b.WriteString("数据库：" + info.DBPath)
		if info.Fallback {
			fmt.Fprintf(&b, "\n提示：请求的端口被占用，已自动改用 %d", info.Port)
		}
	}
	g.setStateText(state)
	g.setDetailText(b.String())
}
