package main

import (
	"database/sql"
	"fmt"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// triBloom 为每部典籍分配一段位图，记录其正文/标题/首行中出现过的全部「三元组」（连续 3 个字符）。
// 复核 3 字以上的连续词前先用它做预过滤：任一元组不在位图中则这本书一定不含该词，可直接排除，
// 免去整本书的读取。布隆过滤器只会误判（多读几本），不会漏判，因此结果与逐字核对完全等价。
type triBloom struct {
	bits         []uint64
	wordsPerBook uint64
	mask         uint64
	ready        atomic.Bool
}

// newTriBloom 分配 nBooks 部书各自的位图：64 位版每部 8KB（约 128MB），32 位版每部 4KB（约 64MB）。
func newTriBloom(nBooks int) *triBloom {
	words := 1024
	if runtime.GOARCH == "386" {
		words = 512
	}
	return &triBloom{
		bits:         make([]uint64, nBooks*words),
		wordsPerBook: uint64(words),
		mask:         uint64(words - 1),
	}
}

func hash3(a, b, c rune) (uint64, uint64) {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	h = (h ^ uint64(uint32(a))) * prime64
	h = (h ^ uint64(uint32(b))) * prime64
	h = (h ^ uint64(uint32(c))) * prime64
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	return h, h*0x9e3779b97f4a7c15 | 1
}

// add 把字符串 s 中的全部三元组记入第 pos 部书的位图。
func (t *triBloom) add(pos int, s string) {
	base := uint64(pos) * t.wordsPerBook
	bits := t.bits[base : base+t.wordsPerBook]
	var p2, p1 rune
	n := 0
	for _, c := range s {
		if n >= 2 {
			h1, h2 := hash3(p2, p1, c)
			for i := uint64(0); i < 3; i++ {
				h := h1 + i*h2
				bits[h&t.mask] |= 1 << ((h >> 10) & 63)
			}
		}
		p2, p1 = p1, c
		n++
	}
}

// maybe 判断字符串 s 的全部三元组是否都可能出现在第 pos 部书中（存在误判，不会有漏判）。
func (t *triBloom) maybe(pos int, s string) bool {
	base := uint64(pos) * t.wordsPerBook
	bits := t.bits[base : base+t.wordsPerBook]
	var p2, p1 rune
	n := 0
	for _, c := range s {
		if n >= 2 {
			h1, h2 := hash3(p2, p1, c)
			for i := uint64(0); i < 3; i++ {
				h := h1 + i*h2
				if bits[h&t.mask]&(1<<((h>>10)&63)) == 0 {
					return false
				}
			}
		}
		p2, p1 = p1, c
		n++
	}
	return true
}

// startBloom 在后台为每部书建立三元组位图：按 book_id 区间切成若干分片，
// 每个分片用独立只读连接并行扫描 sections 表（主键范围扫描）。
// 各分片写入的是不同书的位图段，互不重叠，无需加锁。
// 不影响启动速度；未就绪时复核照常走原有路径。
func (s *Store) startBloom() {
	if len(s.Books) == 0 {
		return
	}
	t := newTriBloom(len(s.Books))
	s.bloom = t
	go func() {
		defer func() { _ = recover() }()
		t0 := time.Now()
		// 先把每部书的首行记入（复核时首行命中即可通过）
		for _, b := range s.Books {
			if b.FirstLine != "" {
				if pos, ok := s.BookPos[b.ID]; ok {
					t.add(pos, b.FirstLine)
				}
			}
		}
		// 按 book_id 排序后切分片，每片负责 [lo, hi] 闭区间的书
		ids := make([]int64, 0, len(s.Books))
		for _, b := range s.Books {
			ids = append(ids, b.ID)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		shards := s.Workers / 2
		if shards < 2 {
			shards = 2
		}
		if shards > len(ids) {
			shards = len(ids)
		}
		if shards > 8 {
			shards = 8
		}
		var wg sync.WaitGroup
		var failed atomic.Bool
		for k := 0; k < shards; k++ {
			lo := ids[k*len(ids)/shards]
			hi := ids[(k+1)*len(ids)/shards-1]
			wg.Add(1)
			go func(lo, hi int64) {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						failed.Store(true)
					}
				}()
				// 构建期间用小缓存连接，避免挤占检索用的缓冲
				db, err := sql.Open("sqlite", buildDSNWithCache(s.DBPath, 2048))
				if err != nil {
					failed.Store(true)
					return
				}
				defer db.Close()
				db.SetMaxOpenConns(1)
				rows, err := db.Query(`SELECT book_id, title, content FROM sections WHERE book_id>=? AND book_id<=? ORDER BY book_id`, lo, hi)
				if err != nil {
					failed.Store(true)
					return
				}
				defer rows.Close()
				for rows.Next() {
					var bid int64
					var title, content string
					if err := rows.Scan(&bid, &title, &content); err != nil {
						failed.Store(true)
						return
					}
					pos, ok := s.BookPos[bid]
					if !ok {
						continue
					}
					if title != "" {
						t.add(pos, title)
					}
					t.add(pos, content)
				}
				if rows.Err() != nil {
					failed.Store(true)
				}
			}(lo, hi)
		}
		wg.Wait()
		if failed.Load() {
			return
		}
		t.ready.Store(true)
		fmt.Printf("[加速索引] 连续词三元组位图已就绪：%s 部典籍，%d MB，耗时 %.2fs\n",
			commas(int64(len(s.Books))), int64(len(t.bits)*8)/(1024*1024), time.Since(t0).Seconds())
	}()
}

// bloomFilter 用三元组位图预先筛掉「一定不含任一复核词」的候选书。
func (s *Store) bloomFilter(ids []int64, hard []string) []int64 {
	t := s.bloom
	if t == nil || !t.ready.Load() {
		return ids
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		pos, ok := s.BookPos[id]
		if !ok {
			continue
		}
		all := true
		for _, u := range hard {
			if !t.maybe(pos, u) {
				all = false
				break
			}
		}
		if all {
			out = append(out, id)
		}
	}
	return out
}
