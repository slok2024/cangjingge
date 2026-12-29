package main

import (
	"bytes"
	"container/list"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// 与 Python 版保持一致：CJK 区段（扩展A、基本区、兼容区）
const cjkRange = `\x{3400}-\x{4dbf}\x{4e00}-\x{9fff}\x{f900}-\x{faff}`

var (
	cjkFullRe  = regexp.MustCompile(`^[` + cjkRange + `]+$`)
	synTitleRe = regexp.MustCompile(`^(?:卷首|第 \d+ 节|.* · \d+)$`)
)

func isCJK(r rune) bool {
	return (r >= 0x3400 && r <= 0x4dbf) || (r >= 0x4e00 && r <= 0x9fff) || (r >= 0xf900 && r <= 0xfaff)
}

func isAlnumRune(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

// parseQuery 把检索词拆成精确单元（units）和倒排词元（tokens），规则与原 Python 版一致：
// 连续的汉字串整体作为一个 unit（长度 >=2 时拆成相邻二字词元）；长度 >=2 的英文数字串转小写后加 "W" 前缀。
func parseQuery(q string) ([]string, []string) {
	units := make([]string, 0, 4)
	tokens := make([]string, 0, 8)
	seenU := make(map[string]bool, 4)
	seenT := make(map[string]bool, 8)
	addU := func(u string) {
		if !seenU[u] {
			seenU[u] = true
			units = append(units, u)
		}
	}
	addT := func(t string) {
		if !seenT[t] {
			seenT[t] = true
			tokens = append(tokens, t)
		}
	}
	rs := []rune(q)
	for i := 0; i < len(rs); {
		r := rs[i]
		if isCJK(r) {
			j := i + 1
			for j < len(rs) && isCJK(rs[j]) {
				j++
			}
			run := rs[i:j]
			addU(string(run))
			if len(run) == 1 {
				addT(string(run))
			} else {
				for k := 0; k+2 <= len(run); k++ {
					addT(string(run[k : k+2]))
				}
			}
			i = j
		} else if isAlnumRune(r) {
			j := i + 1
			for j < len(rs) && isAlnumRune(rs[j]) {
				j++
			}
			if j-i >= 2 {
				ul := strings.ToLower(string(rs[i:j]))
				addU(ul)
				addT("W" + ul)
			}
			i = j
		} else {
			i++
		}
	}
	return units, tokens
}

func ftsExpression(tokens []string) string {
	parts := make([]string, len(tokens))
	for i, t := range tokens {
		parts[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(parts, " AND ")
}

// collapseSpace 等价于 Python 的 re.sub(r"\s+", " ", s).strip()（\s 按 Unicode 空白处理）。
func collapseSpace(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	pending := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if b.Len() > 0 {
				pending = true
			}
			continue
		}
		if pending {
			b.WriteByte(' ')
			pending = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// stripSpaceLower 等价于 re.sub(r"\s+", "", s).lower()。
func stripSpaceLower(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !unicode.IsSpace(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// backRunes 从字节位置 pos 向左回退至多 n 个字符，返回新的字节位置。
func backRunes(s string, pos, n int) int {
	i := pos
	for n > 0 && i > 0 {
		_, sz := utf8.DecodeLastRuneInString(s[:i])
		i -= sz
		n--
	}
	return i
}

// fwdRunes 从字节位置 pos 向右前进至多 n 个字符，返回新的字节位置。
func fwdRunes(s string, pos, n int) int {
	i := pos
	for n > 0 && i < len(s) {
		_, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		n--
	}
	return i
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// truncateRunes 取前 n 个字符。
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for idx := range s {
		if i == n {
			return s[:idx]
		}
		i++
	}
	return s
}

// ---------- 泛型 LRU 缓存 ----------

type lruItem[K comparable, V any] struct {
	key K
	val V
}

type LRU[K comparable, V any] struct {
	mu  sync.Mutex
	cap int
	ll  *list.List
	m   map[K]*list.Element
}

func NewLRU[K comparable, V any](capacity int) *LRU[K, V] {
	return &LRU[K, V]{cap: capacity, ll: list.New(), m: make(map[K]*list.Element, capacity)}
}

func (c *LRU[K, V]) Get(k K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok {
		c.ll.MoveToFront(e)
		return e.Value.(*lruItem[K, V]).val, true
	}
	var zero V
	return zero, false
}

func (c *LRU[K, V]) Put(k K, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok {
		e.Value.(*lruItem[K, V]).val = v
		c.ll.MoveToFront(e)
		return
	}
	e := c.ll.PushFront(&lruItem[K, V]{key: k, val: v})
	c.m[k] = e
	for c.ll.Len() > c.cap {
		last := c.ll.Back()
		if last == nil {
			break
		}
		c.ll.Remove(last)
		delete(c.m, last.Value.(*lruItem[K, V]).key)
	}
}

// ---------- JSON / 编码辅助 ----------

// jsonBytes 序列化为紧凑 UTF-8 JSON（不转义 < > &，与 Python 版一致）。
func jsonBytes(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("{}")
	}
	b := buf.Bytes()
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	return b
}

// percentEncode 等价于 Python urllib.parse.quote(s)：仅保留字母数字与 -_.~，其余按 UTF-8 字节百分号编码。
func percentEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}

// commas 输出带千位分隔符的整数，如 15694 -> 15,694。
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(ch)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
