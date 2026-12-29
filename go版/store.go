package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	_ "modernc.org/sqlite"
)

// 书名首行收录的「今日展卷」候选
var curatedTitles = []string{
	"资治通鉴", "史记", "文心雕龙", "论语", "红楼梦", "伤寒论",
	"道德经", "庄子", "全唐诗", "本草纲目", "三国演义", "世说新语",
}

// Book 对应 books 表的一行。
type Book struct {
	ID         int64
	Path       string
	Title      string
	Root       string
	Category   string
	DirPath    string
	Depth      int
	Size       int64
	Chars      int64
	Lines      int
	SecCount   int
	Author     string
	Dynasty    string
	FirstLine  string
	Summary    string
	TitleLower string
	TitleLen   int
}

// Card 对应 Python 版 standard_book_card。
type Card struct {
	ID       int64  `json:"id"`
	Path     string `json:"path"`
	Title    string `json:"title"`
	Root     string `json:"root"`
	Category string `json:"category"`
	DirPath  string `json:"dir_path"`
	Size     int64  `json:"size"`
	Chars    int64  `json:"chars"`
	SecCount int    `json:"sec_count"`
	Author   string `json:"author"`
	Dynasty  string `json:"dynasty"`
	Summary  string `json:"summary"`
}

func (b *Book) Card() Card {
	return Card{
		ID: b.ID, Path: b.Path, Title: b.Title, Root: b.Root, Category: b.Category,
		DirPath: b.DirPath, Size: b.Size, Chars: b.Chars, SecCount: b.SecCount,
		Author: b.Author, Dynasty: b.Dynasty, Summary: b.Summary,
	}
}

// PublicBook 对应 Python 版 public_book（比 Card 多 depth/lines/first_line）。
type PublicBook struct {
	ID        int64  `json:"id"`
	Path      string `json:"path"`
	Title     string `json:"title"`
	Root      string `json:"root"`
	Category  string `json:"category"`
	DirPath   string `json:"dir_path"`
	Depth     int    `json:"depth"`
	Size      int64  `json:"size"`
	Chars     int64  `json:"chars"`
	Lines     int    `json:"lines"`
	SecCount  int    `json:"sec_count"`
	Author    string `json:"author"`
	Dynasty   string `json:"dynasty"`
	FirstLine string `json:"first_line"`
	Summary   string `json:"summary"`
}

func (b *Book) Public() PublicBook {
	return PublicBook{
		ID: b.ID, Path: b.Path, Title: b.Title, Root: b.Root, Category: b.Category,
		DirPath: b.DirPath, Depth: b.Depth, Size: b.Size, Chars: b.Chars, Lines: b.Lines,
		SecCount: b.SecCount, Author: b.Author, Dynasty: b.Dynasty, FirstLine: b.FirstLine, Summary: b.Summary,
	}
}

type statsPayload struct {
	TotalBooks    int             `json:"total_books"`
	TotalChars    int64           `json:"total_chars"`
	TotalBytes    int64           `json:"total_bytes"`
	TotalSections int             `json:"total_sections"`
	FolderCount   int             `json:"folder_count"`
	Roots         json.RawMessage `json:"roots"`
	TopBooks      json.RawMessage `json:"top_books"`
	BuiltAt       string          `json:"built_at"`
	Source        string          `json:"source"`
	IndexMode     string          `json:"index_mode"`
}

// ScanResult 一本书内的命中统计与首条摘录。
type ScanResult struct {
	Count        int    `json:"count"`
	SectionSeq   int    `json:"section_seq"`
	SectionTitle string `json:"section_title"`
	Snippet      string `json:"snippet"`
}

type SectionMeta struct {
	Seq   int    `json:"seq"`
	Title string `json:"title"`
	Chars int    `json:"chars"`
}

type Section struct {
	Seq     int    `json:"seq"`
	Title   string `json:"title"`
	Chars   int    `json:"chars"`
	Content string `json:"content"`
}

type MatchItem struct {
	Seq     int    `json:"seq"`
	Title   string `json:"title"`
	Count   int    `json:"count"`
	Snippet string `json:"snippet"`
}

// Store 持有数据库连接池、书目与各类缓存。
type Store struct {
	DB         *sql.DB
	Books      []*Book
	BookByID   map[int64]*Book
	BookPos    map[int64]int
	TitleIndex map[string][]int64
	Stats      statsPayload
	StatsJSON  []byte
	Workers    int
	DBPath     string

	bloom *triBloom

	verifyCache     *LRU[string, map[int64]struct{}]
	sectionMetaLRU  *LRU[int64, []SectionMeta]
	scanCache       *LRU[string, ScanResult]
	bookSearchCache *LRU[string, []byte]
	verifySF        singleflight.Group

	stmtSections *sql.Stmt
}

func buildDSN(path string) string {
	cache := 16384 // 每连接 16MB 页缓存
	if runtime.GOARCH == "386" {
		cache = 8192 // 32 位地址空间紧张，减半
	}
	return buildDSNWithCache(path, cache)
}

func buildDSNWithCache(path string, cacheKB int) string {
	p := filepath.ToSlash(path)
	p = strings.ReplaceAll(p, "%", "%25")
	p = strings.ReplaceAll(p, "?", "%3f")
	p = strings.ReplaceAll(p, "#", "%23")
	params := []string{
		"mode=ro",
		"_pragma=busy_timeout(60000)",
		"_pragma=cache_size(-" + strconv.Itoa(cacheKB) + ")",
		"_pragma=temp_store(2)",
		"_pragma=query_only(1)",
	}
	if runtime.GOARCH != "386" {
		// 32 位进程地址空间有限，不做大块 mmap
		params = append(params, "_pragma=mmap_size(2147418112)")
	}
	return "file:" + p + "?" + strings.Join(params, "&")
}

// defaultWorkers 返回当前平台的默认并发数（64 位最多 12，32 位最多 4）。
func defaultWorkers() int {
	n := runtime.NumCPU()
	limit := 12
	if runtime.GOARCH == "386" {
		limit = 4
	}
	if n > limit {
		n = limit
	}
	if n < 2 {
		n = 2
	}
	return n
}

// clampWorkers 把用户指定的并发数限制在合理范围（<=0 表示自动）。
func clampWorkers(w int) int {
	if w <= 0 {
		return defaultWorkers()
	}
	maxW := 32
	if runtime.GOARCH == "386" {
		maxW = 8
	}
	if w > maxW {
		w = maxW
	}
	if w < 1 {
		w = 1
	}
	return w
}

func OpenStore(dbPath string, noBloom bool, workers int) (*Store, error) {
	db, err := sql.Open("sqlite", buildDSN(dbPath))
	if err != nil {
		return nil, err
	}
	// 并发数用于内部 worker 池；连接数预留富余以应对多用户并发访问
	workers = clampWorkers(workers)
	maxConns := workers + 8
	if maxConns < 16 {
		maxConns = 16
	}
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{
		DB:              db,
		BookByID:        make(map[int64]*Book, 16000),
		BookPos:         make(map[int64]int, 16000),
		TitleIndex:      make(map[string][]int64, 16000),
		Workers:         workers,
		DBPath:          dbPath,
		verifyCache:     NewLRU[string, map[int64]struct{}](64),
		sectionMetaLRU:  NewLRU[int64, []SectionMeta](80),
		scanCache:       NewLRU[string, ScanResult](3000),
		bookSearchCache: NewLRU[string, []byte](3000),
	}
	if err := s.loadMeta(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.loadBooks(); err != nil {
		db.Close()
		return nil, err
	}
	s.StatsJSON = jsonBytes(s.Stats)
	if s.stmtSections, err = db.Prepare(`SELECT seq,title,content FROM sections WHERE book_id=? ORDER BY seq`); err != nil {
		db.Close()
		return nil, err
	}
	// 预热连接池：并行打开若干只读连接，减少首个请求的建连开销
	var wg sync.WaitGroup
	for i := 0; i < maxConns; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var one int
			_ = db.QueryRow(`SELECT 1`).Scan(&one)
		}()
	}
	wg.Wait()
	if !noBloom {
		s.startBloom()
	}
	return s, nil
}

func (s *Store) Close() { _ = s.DB.Close() }

func metaInt(m map[string]string, key string, def int64) int64 {
	v, ok := m[key]
	if !ok {
		return def
	}
	var i int64
	if err := json.Unmarshal([]byte(v), &i); err == nil {
		return i
	}
	var f float64
	if err := json.Unmarshal([]byte(v), &f); err == nil {
		return int64(f)
	}
	if n, err := strconv.ParseInt(strings.Trim(v, `"`), 10, 64); err == nil {
		return n
	}
	return def
}

func metaStr(m map[string]string, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal([]byte(v), &s); err == nil {
		return s
	}
	return v
}

func metaRaw(m map[string]string, key string) json.RawMessage {
	v, ok := m[key]
	if !ok || !json.Valid([]byte(v)) {
		return json.RawMessage("[]")
	}
	return json.RawMessage(v)
}

func (s *Store) loadMeta() error {
	rows, err := s.DB.Query(`SELECT key,value FROM meta`)
	if err != nil {
		return err
	}
	defer rows.Close()
	m := make(map[string]string, 16)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		m[k] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	nb := int(metaInt(m, "total_books", 0))
	s.Stats = statsPayload{
		TotalBooks:    nb,
		TotalChars:    metaInt(m, "total_chars", 0),
		TotalBytes:    metaInt(m, "total_bytes", 0),
		TotalSections: int(metaInt(m, "total_sections", 0)),
		FolderCount:   int(metaInt(m, "folder_count", 0)),
		Roots:         metaRaw(m, "roots"),
		TopBooks:      metaRaw(m, "top_books"),
		BuiltAt:       metaStr(m, "built_at"),
		Source:        metaStr(m, "source"),
		IndexMode:     metaStr(m, "index_mode"),
	}
	return nil
}

func (s *Store) loadBooks() error {
	rows, err := s.DB.Query(`SELECT id,path,title,root,category,dir_path,depth,size,chars,lines,sec_count,author,dynasty,first_line,summary FROM books ORDER BY dir_path,title`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		b := new(Book)
		if err := rows.Scan(&b.ID, &b.Path, &b.Title, &b.Root, &b.Category, &b.DirPath, &b.Depth,
			&b.Size, &b.Chars, &b.Lines, &b.SecCount, &b.Author, &b.Dynasty, &b.FirstLine, &b.Summary); err != nil {
			return err
		}
		b.TitleLower = strings.ToLower(b.Title)
		b.TitleLen = runeLen(b.Title)
		s.BookPos[b.ID] = len(s.Books)
		s.Books = append(s.Books, b)
		s.BookByID[b.ID] = b
		s.TitleIndex[b.Title] = append(s.TitleIndex[b.Title], b.ID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if s.Stats.TotalBooks == 0 {
		s.Stats.TotalBooks = len(s.Books)
	}
	return nil
}

// ---------- 复核（3 字及以上连续词） ----------

// verifyBook 判断一本书是否满足全部 hard unit（连续词）：
// 任一 unit 出现在书名首行即算通过该词，否则需要章节正文或标题中包含。
// 整本书只顺序读一遍章节，所有待查词在一次扫描里完成（比逐词 SQL 查询更省 I/O）。
func (s *Store) verifyBook(bid int64, hard []string) bool {
	b := s.BookByID[bid]
	if b == nil {
		return false
	}
	todo := make([]string, 0, len(hard))
	for _, u := range hard {
		if !strings.Contains(b.FirstLine, u) {
			todo = append(todo, u)
		}
	}
	if len(todo) == 0 {
		return true
	}
	rows, err := s.stmtSections.Query(bid)
	if err != nil {
		return false
	}
	defer rows.Close()
	found := make([]bool, len(todo))
	left := len(todo)
	for rows.Next() {
		var seq int
		var title, content string
		if err := rows.Scan(&seq, &title, &content); err != nil {
			return false
		}
		for i, u := range todo {
			if found[i] {
				continue
			}
			if strings.Contains(content, u) || strings.Contains(title, u) {
				found[i] = true
				left--
			}
		}
		if left == 0 {
			return true
		}
	}
	return left == 0
}

func (s *Store) runVerify(candIDs []int64, hard []string) map[int64]struct{} {
	out := make(map[int64]struct{}, len(candIDs)/2+1)
	n := s.Workers
	if n > len(candIDs) {
		n = len(candIDs)
	}
	// 大书优先派发：避免最后一两本大部头拖住整体完成时间
	order := make([]int64, len(candIDs))
	copy(order, candIDs)
	sort.SliceStable(order, func(i, j int) bool {
		bi, bj := s.BookByID[order[i]], s.BookByID[order[j]]
		ci, cj := int64(0), int64(0)
		if bi != nil {
			ci = bi.Chars
		}
		if bj != nil {
			cj = bj.Chars
		}
		return ci > cj
	})
	jobs := make(chan int64)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for bid := range jobs {
				if s.verifyBook(bid, hard) {
					mu.Lock()
					out[bid] = struct{}{}
					mu.Unlock()
				}
			}
		}()
	}
	for _, bid := range order {
		jobs <- bid
	}
	close(jobs)
	wg.Wait()
	return out
}

// verifyHardUnits 复核 3 字以上的连续词：按 book_id 主键定位，逐书检查章节正文/标题/书名首行。
// 结果按「复核词组合」缓存，并发请求同一词时用 singleflight 合并。
func (s *Store) verifyHardUnits(candIDs []int64, hardUnits []string) []int64 {
	if len(hardUnits) == 0 || len(candIDs) == 0 {
		return candIDs
	}
	su := append([]string(nil), hardUnits...)
	sort.Strings(su)
	uniq := su[:0]
	for i, u := range su {
		if i == 0 || u != su[i-1] {
			uniq = append(uniq, u)
		}
	}
	key := strings.Join(uniq, "\x00")
	if hit, ok := s.verifyCache.Get(key); ok {
		return filterBySet(candIDs, hit)
	}
	v, _, _ := s.verifySF.Do(key, func() (any, error) {
		if hit, ok := s.verifyCache.Get(key); ok {
			return hit, nil
		}
		narrow := s.bloomFilter(candIDs, hardUnits)
		hit := s.runVerify(narrow, hardUnits)
		s.verifyCache.Put(key, hit)
		return hit, nil
	})
	return filterBySet(candIDs, v.(map[int64]struct{}))
}

func filterBySet(ids []int64, set map[int64]struct{}) []int64 {
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, ok := set[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

// ---------- 扫描与摘录 ----------

func (s *Store) scanBook(bid int64, units []string) ScanResult {
	var res ScanResult
	rows, err := s.stmtSections.Query(bid)
	if err != nil {
		return res
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var seq int
		var title, content string
		if err := rows.Scan(&seq, &title, &content); err != nil {
			continue
		}
		c := 0
		for _, u := range units {
			c += strings.Count(content, u)
		}
		if !found {
			bestPos := -1
			bestU := ""
			for _, u := range units {
				p := strings.Index(content, u)
				if p != -1 && (bestPos == -1 || p < bestPos) {
					bestPos = p
					bestU = u
				}
			}
			if bestPos != -1 {
				found = true
				res.SectionSeq = seq
				res.SectionTitle = title
				start := backRunes(content, bestPos, 72)
				end := fwdRunes(content, bestPos+len(bestU), 128)
				snip := collapseSpace(content[start:end])
				if start > 0 {
					snip = "…" + snip
				}
				if end < len(content) {
					snip = snip + "…"
				}
				res.Snippet = snip
			}
		}
		res.Count += c
	}
	return res
}

func (s *Store) cachedScan(bid int64, units []string) ScanResult {
	key := strconv.FormatInt(bid, 10) + "|" + strings.Join(units, "\x00")
	if v, ok := s.scanCache.Get(key); ok {
		return v
	}
	v := s.scanBook(bid, units)
	s.scanCache.Put(key, v)
	return v
}

func (s *Store) sectionMeta(bid int64) []SectionMeta {
	if v, ok := s.sectionMetaLRU.Get(bid); ok {
		return v
	}
	rows, err := s.DB.Query(`SELECT seq,title,chars FROM sections WHERE book_id=? ORDER BY seq`, bid)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]SectionMeta, 0, 16)
	for rows.Next() {
		var m SectionMeta
		if err := rows.Scan(&m.Seq, &m.Title, &m.Chars); err != nil {
			continue
		}
		out = append(out, m)
	}
	s.sectionMetaLRU.Put(bid, out)
	return out
}

// rebuildBookText 由数据库分节正文重建整本书的纯文本（下载原文用）。
func (s *Store) rebuildBookText(bid int64) (string, error) {
	rows, err := s.stmtSections.Query(bid)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		var seq int
		var title, content string
		if err := rows.Scan(&seq, &title, &content); err != nil {
			continue
		}
		if title != "" && !synTitleRe.MatchString(title) && !strings.HasPrefix(content, title) {
			sb.WriteString(title)
			sb.WriteByte('\n')
		}
		sb.WriteString(content)
		sb.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	text := sb.String()
	if b := s.BookByID[bid]; b != nil && b.FirstLine != "" {
		head := text
		if runeLen(head) > 4000 {
			head = truncateRunes(head, 4000)
		}
		if !strings.Contains(head, b.FirstLine) {
			text = b.FirstLine + "\n\n" + text
		}
	}
	return text, nil
}

func (s *Store) bookExcerpt(bid int64) (excerpt, title string, seq int) {
	row := s.DB.QueryRow(`SELECT seq,title,content FROM sections WHERE book_id=? ORDER BY seq LIMIT 1`, bid)
	var content string
	if err := row.Scan(&seq, &title, &content); err != nil {
		return "", "", 0
	}
	raw := collapseSpace(content)
	if runeLen(raw) > 190 {
		return truncateRunes(raw, 190) + "…", title, seq
	}
	return raw, title, seq
}

// computeBookSearch 书内检索：返回序列化好的 JSON 字节（带缓存）。
func (s *Store) computeBookSearch(bid int64, q string, units []string, t0 time.Time) ([]byte, error) {
	key := "b|" + strconv.FormatInt(bid, 10) + "|" + strings.Join(units, "\x00")
	if b, ok := s.bookSearchCache.Get(key); ok {
		return b, nil
	}
	matches := make([]MatchItem, 0, 8)
	totalOcc, matchCount := 0, 0
	truncated := false
	rows, err := s.stmtSections.Query(bid)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var seq int
		var title, content string
		if err := rows.Scan(&seq, &title, &content); err != nil {
			continue
		}
		occ := 0
		for _, u := range units {
			occ += strings.Count(content, u)
		}
		if occ == 0 {
			continue
		}
		matchCount++
		totalOcc += occ
		if len(matches) < 100 {
			bestPos, bestU := -1, ""
			for _, u := range units {
				p := strings.Index(content, u)
				if p != -1 && (bestPos == -1 || p < bestPos) {
					bestPos = p
					bestU = u
				}
			}
			if bestPos < 0 {
				bestPos = 0
			}
			start := backRunes(content, bestPos, 42)
			end := fwdRunes(content, bestPos+len(bestU), 82)
			snip := collapseSpace(content[start:end])
			if start > 0 {
				snip = "…" + snip
			}
			if end < len(content) {
				snip = snip + "…"
			}
			matches = append(matches, MatchItem{Seq: seq, Title: title, Count: occ, Snippet: snip})
		} else {
			truncated = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	elapsed := time.Since(t0).Milliseconds()
	if elapsed < 1 {
		elapsed = 1
	}
	payload := bookSearchPayload{
		Q: q, Matches: matches, MatchCount: matchCount, OccurrenceCount: totalOcc,
		ElapsedMs: elapsed, Truncated: truncated, Units: units,
	}
	b := jsonBytes(payload)
	s.bookSearchCache.Put(key, b)
	return b, nil
}

func (s *Store) rebuildTextFor(bid int64) string {
	t, _ := s.rebuildBookText(bid)
	return t
}

func describeDSNError(err error) string {
	return fmt.Sprintf("数据库错误：%v", err)
}
