package main

import (
	"compress/gzip"
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type App struct {
	store       *Store
	htmlRaw     []byte
	htmlGz      []byte
	setupRaw    []byte
	setupGz     []byte
	searchCache *LRU[searchKey, []byte]

	// 设置模式：未载入数据库时使用
	noBloom bool
	workers int
	exeDir  string
}

type searchKey struct {
	Q    string
	Root string
	Page int
	Size int
}

type searchResult struct {
	Card
	Count        int    `json:"count"`
	SectionSeq   int    `json:"section_seq"`
	SectionTitle string `json:"section_title"`
	Snippet      string `json:"snippet"`
}

type searchPayload struct {
	Q          string         `json:"q"`
	Root       string         `json:"root"`
	Page       int            `json:"page"`
	PageSize   int            `json:"page_size"`
	Total      int            `json:"total"`
	TitleTotal int            `json:"title_total"`
	TitleHits  []Card         `json:"title_hits"`
	Results    []searchResult `json:"results"`
	Units      []string       `json:"units"`
	ElapsedMs  int64          `json:"elapsed_ms"`
	Truncated  bool           `json:"truncated"`
}

type suggestPayload struct {
	Q     string `json:"q"`
	Items []Card `json:"items"`
}

type randomPayload struct {
	Card
	Excerpt      string `json:"excerpt"`
	SectionTitle string `json:"section_title"`
	SectionSeq   int    `json:"section_seq"`
}

type bookFullPayload struct {
	Book          PublicBook    `json:"book"`
	Sections      []SectionMeta `json:"sections"`
	Section       Section       `json:"section"`
	TotalSections int           `json:"total_sections"`
}

type bookSectionPayload struct {
	BookID        int64   `json:"book_id"`
	Section       Section `json:"section"`
	TotalSections int     `json:"total_sections"`
}

type bookSearchPayload struct {
	Q               string      `json:"q"`
	Matches         []MatchItem `json:"matches"`
	MatchCount      int         `json:"match_count"`
	OccurrenceCount int         `json:"occurrence_count"`
	ElapsedMs       int64       `json:"elapsed_ms"`
	Truncated       bool        `json:"truncated"`
	Units           []string    `json:"units"`
}

type errorPayload struct {
	Error string `json:"error"`
}

type loadResult struct {
	OK    string `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
}

type scanResult struct {
	DBs []map[string]any `json:"dbs"`
}

// statusWriter 记录是否已写出响应头，供 panic 恢复时判断能否补发 500。
type statusWriter struct {
	http.ResponseWriter
	wrote bool
}

func (sw *statusWriter) WriteHeader(code int) {
	sw.wrote = true
	sw.ResponseWriter.WriteHeader(code)
}

func (sw *statusWriter) Write(b []byte) (int, error) {
	sw.wrote = true
	return sw.ResponseWriter.Write(b)
}

func compressBytes(raw []byte) []byte {
	if len(raw) <= 4096 {
		return nil
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil
	}
	if _, werr := zw.Write(raw); werr != nil {
		return nil
	}
	if zw.Close() != nil {
		return nil
	}
	return buf.Bytes()
}

func NewApp(store *Store, htmlRaw, setupRaw []byte, dbPath string) *App {
	_ = dbPath // 保留，后续可能需要引用
	a := &App{
		store:       store,
		htmlRaw:     htmlRaw,
		setupRaw:    setupRaw,
		searchCache: NewLRU[searchKey, []byte](40),
	}
	a.htmlGz = compressBytes(htmlRaw)
	a.setupGz = compressBytes(setupRaw)
	return a
}

func (a *App) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	sw := &statusWriter{ResponseWriter: rw}
	defer func() {
		if rec := recover(); rec != nil {
			fmt.Println("[api-error]", r.URL.Path, rec)
			if !sw.wrote {
				a.sendJSON(sw, 500, jsonBytes(errorPayload{Error: fmt.Sprintf("服务内部错误：%v", rec)}))
			}
		}
	}()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		a.sendJSON(sw, 405, jsonBytes(errorPayload{Error: "不支持的请求方法"}))
		return
	}
	p := r.URL.Path
	switch {
	case p == "/" || p == "/index.html" || p == "/古籍总览.html":
		a.serveHTML(sw, r)
	case p == "/setup.html":
		a.serveSetup(sw, r)
	case p == "/favicon.ico":
		sw.Header().Set("Content-Length", "0")
		sw.WriteHeader(204)
	case p == "/api/scan-dbs":
		a.apiScanDBs(sw)
	case p == "/api/load-db":
		a.apiLoadDB(sw, r)
	case p == "/api/stats":
		if a.store == nil {
			a.sendError(sw, 503, "数据库尚未加载")
			return
		}
		a.sendJSON(sw, 200, a.store.StatsJSON)
	case p == "/api/suggest":
		if !a.requireStore(sw) {
			return
		}
		a.apiSuggest(sw, r)
	case p == "/api/search":
		if !a.requireStore(sw) {
			return
		}
		a.apiSearch(sw, r)
	case p == "/api/random":
		if !a.requireStore(sw) {
			return
		}
		a.apiRandom(sw, r)
	case strings.HasPrefix(p, "/api/book/"):
		if !a.requireStore(sw) {
			return
		}
		a.apiBook(sw, r)
	case strings.HasPrefix(p, "/api/raw/"):
		if !a.requireStore(sw) {
			return
		}
		a.apiRaw(sw, r)
	default:
		a.sendJSON(sw, 404, jsonBytes(errorPayload{Error: "接口不存在"}))
	}
}

func (a *App) requireStore(w http.ResponseWriter) bool {
	if a.store == nil {
		a.sendError(w, 503, "数据库尚未加载，请先打开配置页面选择数据库")
		return false
	}
	return true
}

func (a *App) sendJSON(w http.ResponseWriter, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (a *App) sendError(w http.ResponseWriter, status int, msg string) {
	a.sendJSON(w, status, jsonBytes(errorPayload{Error: msg}))
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip")
}

func (a *App) serveFile(w http.ResponseWriter, r *http.Request, raw, gz []byte) {
	h := w.Header()
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	if gz != nil && acceptsGzip(r) {
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Encoding", "gzip")
		h.Set("Vary", "Accept-Encoding")
		h.Set("Content-Length", strconv.Itoa(len(gz)))
		w.WriteHeader(200)
		_, _ = w.Write(gz)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(200)
	_, _ = w.Write(raw)
}

func (a *App) serveHTML(w http.ResponseWriter, r *http.Request) {
	if a.store == nil {
		// 未载入数据库，自动重定向到配置页面
		http.Redirect(w, r, "/setup.html", http.StatusFound)
		return
	}
	a.serveFile(w, r, a.htmlRaw, a.htmlGz)
}

func (a *App) serveSetup(w http.ResponseWriter, r *http.Request) {
	a.serveFile(w, r, a.setupRaw, a.setupGz)
}

// ---------- Database management routes ----------

func (a *App) apiScanDBs(w http.ResponseWriter) {
	dir := a.exeDir
	if dir == "" {
		dir = exeDir()
	}
	dbs := scanSQLiteFiles(dir)
	a.sendJSON(w, 200, jsonBytes(scanResult{DBs: dbs}))
}

func (a *App) apiLoadDB(w http.ResponseWriter, r *http.Request) {
	path_ := strings.TrimSpace(r.URL.Query().Get("path"))
	if path_ == "" {
		a.sendError(w, 400, "缺少 path 参数")
		return
	}
	if _, err := os.Stat(path_); err != nil {
		a.sendError(w, 404, "数据库文件不存在："+err.Error())
		return
	}

	fmt.Println("正在载入数据库：" + path_)
	store, err := OpenStore(path_, a.noBloom, a.workers)
	if err != nil {
		a.sendError(w, 500, "载入数据库失败："+err.Error())
		return
	}

	if a.store != nil {
		a.store.Close()
	}
	a.store = store

	fmt.Printf("数据库已加载：%s 部典籍 / %.2f 亿字 / %.2f GB\n",
		commas(int64(store.Stats.TotalBooks)), float64(store.Stats.TotalChars)/1e8,
		float64(store.Stats.TotalBytes)/(1024*1024*1024))

	a.sendJSON(w, 200, jsonBytes(loadResult{OK: "数据库已加载"}))
}

// ---------- /api/suggest ----------

func (a *App) apiSuggest(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 7
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 12 {
		limit = 12
	}
	if q == "" {
		a.sendJSON(w, 200, jsonBytes(suggestPayload{Q: q, Items: []Card{}}))
		return
	}
	qc := stripSpaceLower(q)
	exact := make([]*Book, 0, 4)
	starts := make([]*Book, 0, 16)
	contains := make([]*Book, 0, 16)
	for _, b := range a.store.Books {
		tl := b.TitleLower
		if tl == qc {
			exact = append(exact, b)
		} else if strings.HasPrefix(tl, qc) {
			starts = append(starts, b)
		} else if strings.Contains(tl, qc) {
			contains = append(contains, b)
		}
	}
	less := func(x, y *Book) bool {
		if x.TitleLen != y.TitleLen {
			return x.TitleLen < y.TitleLen
		}
		return x.Chars < y.Chars
	}
	sort.SliceStable(starts, func(i, j int) bool { return less(starts[i], starts[j]) })
	sort.SliceStable(contains, func(i, j int) bool { return less(contains[i], contains[j]) })
	items := make([]Card, 0, limit)
	add := func(bs []*Book) {
		for _, b := range bs {
			if len(items) >= limit {
				return
			}
			items = append(items, b.Card())
		}
	}
	add(exact)
	add(starts)
	add(contains)
	a.sendJSON(w, 200, jsonBytes(suggestPayload{Q: q, Items: items}))
}

// ---------- /api/search ----------

func (a *App) titleHitsFor(q string, units []string, root string, limit int) ([]Card, int) {
	qc := stripSpaceLower(q)
	type hit struct {
		score int
		b     *Book
	}
	hits := make([]hit, 0, 16)
	for _, b := range a.store.Books {
		if root != "" && b.Root != root {
			continue
		}
		tl := b.TitleLower
		if qc != "" && strings.Contains(tl, qc) {
			score := 2
			if tl == qc {
				score = 0
			} else if strings.HasPrefix(tl, qc) {
				score = 1
			}
			hits = append(hits, hit{score, b})
		} else if len(units) > 0 {
			all := true
			for _, u := range units {
				if !strings.Contains(tl, u) {
					all = false
					break
				}
			}
			if all {
				hits = append(hits, hit{3, b})
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score < hits[j].score
		}
		if hits[i].b.TitleLen != hits[j].b.TitleLen {
			return hits[i].b.TitleLen < hits[j].b.TitleLen
		}
		return hits[i].b.Chars < hits[j].b.Chars
	})
	n := len(hits)
	if n > limit {
		n = limit
	}
	out := make([]Card, 0, n)
	for _, h := range hits[:n] {
		out = append(out, h.b.Card())
	}
	return out, len(hits)
}

func (a *App) apiSearch(w http.ResponseWriter, r *http.Request) {
	t0 := time.Now()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	root := strings.TrimSpace(r.URL.Query().Get("root"))
	page := 1
	if v := r.URL.Query().Get("page"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			page = n
		}
	}
	size := 12
	if v := r.URL.Query().Get("size"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 1 {
				n = 1
			}
			if n > 30 {
				n = 30
			}
			size = n
		}
	}
	empty := func(elapsed int64) {
		a.sendJSON(w, 200, jsonBytes(searchPayload{
			Q: q, Root: root, Page: 1, PageSize: size, Total: 0, TitleTotal: 0,
			TitleHits: []Card{}, Results: []searchResult{}, Units: []string{}, ElapsedMs: elapsed, Truncated: false,
		}))
	}
	if q == "" {
		empty(1)
		return
	}
	units, tokens := parseQuery(q)
	if len(units) == 0 || len(tokens) == 0 {
		el := time.Since(t0).Milliseconds()
		if el < 1 {
			el = 1
		}
		empty(el)
		return
	}
	key := searchKey{Q: q, Root: root, Page: page, Size: size}
	if b, ok := a.searchCache.Get(key); ok {
		a.sendJSON(w, 200, b)
		return
	}
	s := a.store
	var candIDs []int64
	expr := ftsExpression(tokens)
	rows, err := s.DB.Query(`SELECT rowid FROM search_fts WHERE search_fts MATCH ?`, expr)
	if err != nil {
		fmt.Println("[fts-error]", q, expr, err)
	} else {
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err == nil {
				if _, ok := s.BookByID[id]; ok {
					candIDs = append(candIDs, id)
				}
			}
		}
		rows.Close()
	}
	hard := make([]string, 0, 2)
	for _, u := range units {
		if cjkFullRe.MatchString(u) && runeLen(u) >= 3 {
			hard = append(hard, u)
		}
	}
	// 复核在分藏过滤之前做：复核结果缓存按「复核词组合」共享，与分藏无关
	if len(hard) > 0 && len(candIDs) > 0 {
		candIDs = s.verifyHardUnits(candIDs, hard)
	}
	if root != "" {
		kept := candIDs[:0]
		for _, id := range candIDs {
			if b := s.BookByID[id]; b != nil && b.Root == root {
				kept = append(kept, id)
			}
		}
		candIDs = kept
	}
	titleHits, titleTotal := a.titleHitsFor(q, units, root, 12)
	qc := stripSpaceLower(q)
	rank := func(b *Book) int {
		tl := b.TitleLower
		if tl == qc {
			return 0
		}
		if qc != "" && strings.Contains(tl, qc) {
			return 1
		}
		for _, u := range units {
			if strings.Contains(tl, u) {
				return 2
			}
		}
		return 3
	}
	sort.SliceStable(candIDs, func(i, j int) bool {
		bi, bj := s.BookByID[candIDs[i]], s.BookByID[candIDs[j]]
		ri, rj := rank(bi), rank(bj)
		if ri != rj {
			return ri < rj
		}
		if bi.Chars != bj.Chars {
			return bi.Chars < bj.Chars
		}
		return bi.ID < bj.ID
	})
	total := len(candIDs)
	start := (page - 1) * size
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	pageIDs := candIDs[start:end]
	results := make([]searchResult, len(pageIDs))
	if len(pageIDs) > 0 {
		sem := make(chan struct{}, s.Workers)
		var wg sync.WaitGroup
		for i, bid := range pageIDs {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int, bid int64) {
				defer wg.Done()
				defer func() { <-sem }()
				b := s.BookByID[bid]
				scan := s.cachedScan(bid, units)
				results[i] = searchResult{
					Card: b.Card(), Count: scan.Count, SectionSeq: scan.SectionSeq,
					SectionTitle: scan.SectionTitle, Snippet: scan.Snippet,
				}
			}(i, bid)
		}
		wg.Wait()
	}
	elapsed := time.Since(t0).Milliseconds()
	if elapsed < 1 {
		elapsed = 1
	}
	payload := searchPayload{
		Q: q, Root: root, Page: page, PageSize: size, Total: total, TitleTotal: titleTotal,
		TitleHits: titleHits, Results: results, Units: units, ElapsedMs: elapsed, Truncated: false,
	}
	body := jsonBytes(payload)
	a.searchCache.Put(key, body)
	a.sendJSON(w, 200, body)
}

// ---------- /api/random ----------

func (a *App) apiRandom(w http.ResponseWriter, r *http.Request) {
	s := a.store
	root := strings.TrimSpace(r.URL.Query().Get("root"))
	curated := false
	switch r.URL.Query().Get("curated") {
	case "1", "true", "yes":
		curated = true
	}
	exclude := int64(0)
	if v := r.URL.Query().Get("exclude"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			exclude = n
		}
	}
	var bid int64
	if curated {
		pool := make([]int64, 0, 8)
		for _, t := range curatedTitles {
			for _, i := range s.TitleIndex[t] {
				if (root == "" || s.BookByID[i].Root == root) && i != exclude {
					pool = append(pool, i)
				}
			}
			if len(pool) > 0 {
				break
			}
		}
		if len(pool) > 0 {
			bid = pool[int(time.Now().UnixMilli())%len(pool)]
		}
	}
	if bid == 0 {
		row := s.DB.QueryRow(`SELECT id FROM books WHERE id != ? AND (? = '' OR root = ?) ORDER BY RANDOM() LIMIT 1`, exclude, root, root)
		if err := row.Scan(&bid); err != nil {
			a.sendError(w, 404, "未找到书籍")
			return
		}
	}
	b := s.BookByID[bid]
	if b == nil {
		a.sendError(w, 404, "未找到书籍")
		return
	}
	excerpt, secTitle, secSeq := s.bookExcerpt(bid)
	a.sendJSON(w, 200, jsonBytes(randomPayload{
		Card: b.Card(), Excerpt: excerpt, SectionTitle: secTitle, SectionSeq: secSeq,
	}))
}

// ---------- /api/book/... ----------

func (a *App) apiBook(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/book/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		a.sendError(w, 400, "书籍编号无效")
		return
	}
	bid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		a.sendError(w, 400, "书籍编号无效")
		return
	}
	if len(parts) >= 2 && parts[1] == "search" {
		if _, ok := a.store.BookByID[bid]; !ok {
			a.sendError(w, 404, "未找到这本书")
			return
		}
		a.apiBookSearch(w, r, bid)
		return
	}
	b := a.store.BookByID[bid]
	if b == nil {
		a.sendError(w, 404, "未找到这本书")
		return
	}
	s := a.store
	metas := s.sectionMeta(bid)
	totalSec := len(metas)
	var reqSeq int
	sectionRoute := len(parts) >= 3 && parts[1] == "section"
	if sectionRoute {
		n, err := strconv.Atoi(parts[2])
		if err != nil {
			a.sendError(w, 400, "章节编号无效")
			return
		}
		reqSeq = n
	} else {
		if v := r.URL.Query().Get("section"); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				reqSeq = n
			}
		}
	}
	if reqSeq < 0 {
		reqSeq = 0
	}
	if reqSeq > totalSec-1 {
		reqSeq = totalSec - 1
		if reqSeq < 0 {
			reqSeq = 0
		}
	}
	var sec Section
	err = s.DB.QueryRow(`SELECT seq,title,chars,content FROM sections WHERE book_id=? AND seq=?`, bid, reqSeq).
		Scan(&sec.Seq, &sec.Title, &sec.Chars, &sec.Content)
	if err != nil {
		a.sendError(w, 404, "未找到该章节")
		return
	}
	if sectionRoute {
		a.sendJSON(w, 200, jsonBytes(bookSectionPayload{BookID: bid, Section: sec, TotalSections: totalSec}))
		return
	}
	a.sendJSON(w, 200, jsonBytes(bookFullPayload{Book: b.Public(), Sections: metas, Section: sec, TotalSections: totalSec}))
}

func (a *App) apiBookSearch(w http.ResponseWriter, r *http.Request, bid int64) {
	t0 := time.Now()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	units, _ := parseQuery(q)
	if len(units) == 0 {
		a.sendJSON(w, 200, jsonBytes(bookSearchPayload{
			Q: q, Matches: []MatchItem{}, MatchCount: 0, OccurrenceCount: 0, ElapsedMs: 1, Truncated: false, Units: []string{},
		}))
		return
	}
	body, err := a.store.computeBookSearch(bid, q, units, t0)
	if err != nil {
		a.sendError(w, 500, "服务内部错误："+err.Error())
		return
	}
	a.sendJSON(w, 200, body)
}

// ---------- /api/raw/... ----------

func (a *App) apiRaw(w http.ResponseWriter, r *http.Request) {
	rawID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/raw/"), "/")
	bid, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		a.sendError(w, 400, "书籍编号无效")
		return
	}
	b := a.store.BookByID[bid]
	if b == nil {
		a.sendError(w, 404, "未找到这本书")
		return
	}
	text, err := a.store.rebuildBookText(bid)
	if err != nil || text == "" {
		a.sendError(w, 404, "未找到原文")
		return
	}
	data := []byte(text)
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	switch r.URL.Query().Get("download") {
	case "1", "true", "yes":
		h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+percentEncode(path.Base(b.Path)))
	}
	w.WriteHeader(200)
	_, _ = w.Write(data)
}