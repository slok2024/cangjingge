# -*- coding: utf-8 -*-
"""殆知阁 · 古籍总览 —— 本地零依赖服务（Python 标准库 + SQLite FTS5）。

用法：双击「启动古籍库.bat」，或在命令行运行 `python server.py` / `server.exe`。
仅绑定 127.0.0.1，所有数据均来自同目录下的 古籍总库.sqlite 与 古籍总览.html。
"""
import os
import re
import sys
import json
import time
import html
import gzip
import sqlite3
import argparse
import threading
import webbrowser
from pathlib import Path
from collections import OrderedDict
from functools import lru_cache
from concurrent.futures import ThreadPoolExecutor
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse, parse_qs, quote, unquote

if getattr(sys, "frozen", False):
    # 以 exe 方式运行时，数据文件与 exe 放在同一目录
    BASE = Path(sys.executable).resolve().parent
else:
    BASE = Path(__file__).resolve().parent
DB_PATH = BASE / "古籍总库.sqlite"
HTML_PATH = BASE / "古籍总览.html"

CJK_CLASS = r"\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff"
CJK_RUN_RE = re.compile(f"[{CJK_CLASS}]+")
UNIT_RE = re.compile(f"[{CJK_CLASS}]+|[A-Za-z0-9]{{2,}}")
CJK_FULL_RE = re.compile(f"^[{CJK_CLASS}]+$")
WS_RE = re.compile(r"\s+")

CURATED_TITLES = [
    "资治通鉴", "史记", "文心雕龙", "论语", "红楼梦", "伤寒论",
    "道德经", "庄子", "全唐诗", "本草纲目", "三国演义", "世说新语",
]

BOOKS = {}
STATS = {}
META = {}
TITLE_INDEX = {}
SECTION_META_CACHE = OrderedDict()
SCAN_CACHE = OrderedDict()
SEARCH_CACHE = OrderedDict()
VERIFY_CACHE = OrderedDict()
HTML_CACHE = {"mtime": None, "raw": None, "gzip": None}
CACHE_LOCK = threading.Lock()
VERIFY_POOL = ThreadPoolExecutor(max_workers=12, thread_name_prefix="verify")
_THREAD_DB = threading.local()

# 分节时自动生成的合成标题（如“卷首”“第 3 节”“某标题 · 2”），原文中并不存在，复核时不能计入。
SYN_TITLE_RE = re.compile(r"^(?:卷首|第 \d+ 节|.* · \d+)$")


def _verify_conn():
    """每个工作线程复用一个只读连接（开启 mmap），避免反复建立连接。"""
    conn = getattr(_THREAD_DB, "conn", None)
    if conn is None:
        conn = sqlite3.connect(str(DB_PATH), timeout=60)
        conn.execute("PRAGMA query_only=ON")
        conn.execute("PRAGMA cache_size=-65536")
        conn.execute("PRAGMA temp_store=MEMORY")
        try:
            conn.execute("PRAGMA mmap_size=6442450944")
        except sqlite3.Error:
            pass
        _THREAD_DB.conn = conn
    return conn


def _verify_book(bid, hard_units):
    """在 SQLite 的章节正文、章节标题与书名首行里做子串检查。"""
    b = BOOKS.get(bid)
    if not b:
        return None
    header = b.get("first_line") or ""
    todo = [u for u in hard_units if u not in header]
    if not todo:
        return bid
    try:
        conn = _verify_conn()
        for u in todo:
            row = conn.execute(
                "SELECT 1 FROM sections WHERE book_id=? AND (instr(content,?)>0 OR instr(title,?)>0) LIMIT 1",
                (bid, u, u),
            ).fetchone()
            if not row:
                return None
        return bid
    except sqlite3.Error:
        return None


def verify_hard_units(cand_ids, hard_units):
    """复核 3 字以上的连续词：直接在 SQLite 的章节正文/标题中做子串检查。

    FTS 只存每本书的二字词元集合，可能把分散出现的二元组误判为连续词句。
    复核只读数据库（sections 表，按 book_id 主键定位），结果按“复核词组合”缓存，
    同一词再次检索（含翻页、切换分藏）无需重复计算。
    """
    if not hard_units or not cand_ids:
        return cand_ids
    key = tuple(sorted(set(hard_units)))
    with CACHE_LOCK:
        hit = VERIFY_CACHE.get(key)
        if hit is not None:
            VERIFY_CACHE.move_to_end(key)
    if hit is None:
        if len(cand_ids) == 1:
            one = _verify_book(cand_ids[0], hard_units)
            keep = {one} if one is not None else set()
        else:
            keep = {x for x in VERIFY_POOL.map(lambda b: _verify_book(b, hard_units), cand_ids) if x is not None}
        hit = frozenset(keep)
        with CACHE_LOCK:
            VERIFY_CACHE[key] = hit
            VERIFY_CACHE.move_to_end(key)
            while len(VERIFY_CACHE) > 64:
                VERIFY_CACHE.popitem(last=False)
    return [bid for bid in cand_ids if bid in hit]


def rebuild_book_text(conn, bid):
    """由数据库分节重建整本书的纯文本（下载原文用）。"""
    parts = []
    for row in conn.execute("SELECT seq,title,content FROM sections WHERE book_id=? ORDER BY seq", (bid,)):
        title = row["title"] or ""
        content = row["content"] or ""
        if title and not SYN_TITLE_RE.match(title) and not content.startswith(title):
            parts.append(title + "\n")
        parts.append(content)
        parts.append("\n")
    text = "".join(parts)
    header = (BOOKS.get(bid) or {}).get("first_line") or ""
    if header and header not in text[:4000]:
        text = header + "\n\n" + text
    return text


def qlog(*a):
    print(*a, flush=True)


def load_library():
    global BOOKS, STATS, META, TITLE_INDEX
    if not DB_PATH.exists():
        raise FileNotFoundError(f"未找到数据库：{DB_PATH}")
    conn = sqlite3.connect(str(DB_PATH))
    conn.row_factory = sqlite3.Row
    try:
        for row in conn.execute("SELECT key,value FROM meta"):
            try:
                META[row["key"]] = json.loads(row["value"])
            except Exception:
                META[row["key"]] = row["value"]
        BOOKS = {}
        TITLE_INDEX = {}
        for row in conn.execute(
            "SELECT id,path,title,root,category,dir_path,depth,size,chars,lines,sec_count,author,dynasty,first_line,summary FROM books ORDER BY dir_path,title"
        ):
            b = dict(row)
            BOOKS[b["id"]] = b
            TITLE_INDEX.setdefault(b["title"], []).append(b["id"])
        STATS = {
            "total_books": META.get("total_books", len(BOOKS)),
            "total_chars": META.get("total_chars", 0),
            "total_bytes": META.get("total_bytes", 0),
            "total_sections": META.get("total_sections", 0),
            "folder_count": META.get("folder_count", 0),
            "roots": META.get("roots", []),
            "top_books": META.get("top_books", []),
            "built_at": META.get("built_at", ""),
            "source": META.get("source", ""),
            "index_mode": META.get("index_mode", ""),
        }
    finally:
        conn.close()


def db_connect():
    conn = sqlite3.connect(str(DB_PATH), timeout=30)
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA query_only=ON")
    conn.execute("PRAGMA temp_store=MEMORY")
    conn.execute("PRAGMA cache_size=-40000")
    return conn


def collapse(s):
    return WS_RE.sub(" ", s).strip()


def parse_query(q):
    """Return (units, tokens). Units are exact CJK runs or lowercase ASCII words."""
    units = []
    tokens = []
    for m in UNIT_RE.finditer(q or ""):
        u = m.group(0)
        if CJK_FULL_RE.match(u):
            units.append(u)
            if len(u) == 1:
                tokens.append(u)
            else:
                tokens.extend(u[i:i + 2] for i in range(len(u) - 1))
        else:
            ul = u.lower()
            units.append(ul)
            tokens.append("W" + ul)
    seen = set()
    uniq_tokens = []
    for t in tokens:
        if t not in seen:
            seen.add(t)
            uniq_tokens.append(t)
    uniq_units = []
    for u in units:
        if u not in uniq_units:
            uniq_units.append(u)
    return uniq_units, uniq_tokens


def fts_expression(tokens):
    return " AND ".join('"' + t.replace('"', '""') + '"' for t in tokens)


def scan_book(conn, bid, units):
    """Locate the first match, a plain-text snippet and occurrence count in one book."""
    total = 0
    snippet = ""
    sec_seq = 0
    sec_title = ""
    found = False
    for row in conn.execute("SELECT seq,title,content FROM sections WHERE book_id=? ORDER BY seq", (bid,)):
        seq, title, content = row["seq"], row["title"], row["content"]
        c = 0
        for u in units:
            c += content.count(u)
        if not found:
            best_pos = None
            best_u = None
            for u in units:
                p = content.find(u)
                if p != -1 and (best_pos is None or p < best_pos):
                    best_pos = p
                    best_u = u
            if best_pos is not None:
                found = True
                sec_seq = seq
                sec_title = title
                start = max(0, best_pos - 72)
                end = min(len(content), best_pos + len(best_u) + 128)
                raw = WS_RE.sub(" ", content[start:end]).strip()
                snippet = ("…" if start > 0 else "") + raw + ("…" if end < len(content) else "")
        if c:
            total += c
    return {"count": total, "section_seq": sec_seq, "section_title": sec_title, "snippet": snippet}


def cached_scan(conn, bid, units):
    key = (bid, tuple(units))
    with CACHE_LOCK:
        val = SCAN_CACHE.get(key)
        if val is not None:
            SCAN_CACHE.move_to_end(key)
            return val
    val = scan_book(conn, bid, units)
    with CACHE_LOCK:
        SCAN_CACHE[key] = val
        SCAN_CACHE.move_to_end(key)
        while len(SCAN_CACHE) > 3000:
            SCAN_CACHE.popitem(last=False)
    return val


def title_hits_for(q, units, root="", limit=12):
    q_compact = WS_RE.sub("", q or "").lower()
    hits = []
    for b in BOOKS.values():
        if root and b["root"] != root:
            continue
        t = b["title"]
        tl = t.lower()
        if q_compact and q_compact in tl:
            if tl == q_compact:
                score = 0
            elif tl.startswith(q_compact):
                score = 1
            else:
                score = 2
            hits.append((score, len(t), b["chars"], b))
        elif units and all(u in tl for u in units):
            hits.append((3, len(t), b["chars"], b))
    hits.sort(key=lambda x: (x[0], x[1], x[2]))
    return [h[3] for h in hits[:limit]], len(hits)


def section_meta(conn, bid):
    with CACHE_LOCK:
        if bid in SECTION_META_CACHE:
            SECTION_META_CACHE.move_to_end(bid)
            return SECTION_META_CACHE[bid]
    rows = conn.execute("SELECT seq,title,chars FROM sections WHERE book_id=? ORDER BY seq", (bid,)).fetchall()
    data = [{"seq": r["seq"], "title": r["title"], "chars": r["chars"]} for r in rows]
    with CACHE_LOCK:
        SECTION_META_CACHE[bid] = data
        SECTION_META_CACHE.move_to_end(bid)
        while len(SECTION_META_CACHE) > 80:
            SECTION_META_CACHE.popitem(last=False)
    return data


def public_book(b):
    return {
        "id": b["id"], "path": b["path"], "title": b["title"], "root": b["root"],
        "category": b["category"], "dir_path": b["dir_path"], "depth": b["depth"],
        "size": b["size"], "chars": b["chars"], "lines": b["lines"], "sec_count": b["sec_count"],
        "author": b["author"], "dynasty": b["dynasty"], "first_line": b["first_line"], "summary": b["summary"],
    }


def book_excerpt(conn, bid, length=200):
    row = conn.execute("SELECT seq,title,content FROM sections WHERE book_id=? ORDER BY seq LIMIT 1", (bid,)).fetchone()
    if not row:
        return "", "", 0
    raw = WS_RE.sub(" ", row["content"]).strip()
    return raw[:length] + ("…" if len(raw) > length else ""), row["title"], row["seq"]


class Handler(BaseHTTPRequestHandler):
    server_version = "DaizhigeLocal/1.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        pass

    # ----- helpers -----
    def send_json(self, obj, status=200):
        body = json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.end_headers()
        try:
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def send_bytes(self, data, ctype, status=200, extra=None):
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-cache")
        self.send_header("X-Content-Type-Options", "nosniff")
        if extra:
            for k, v in extra.items():
                self.send_header(k, v)
        self.end_headers()
        try:
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def accepts_gzip(self):
        return "gzip" in (self.headers.get("Accept-Encoding", "") or "").lower()

    def send_html_gzip(self, data, gz):
        if gz is not None and self.accepts_gzip():
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Encoding", "gzip")
            self.send_header("Vary", "Accept-Encoding")
            self.send_header("Content-Length", str(len(gz)))
            self.send_header("Cache-Control", "no-cache")
            self.send_header("X-Content-Type-Options", "nosniff")
            self.end_headers()
            try:
                self.wfile.write(gz)
            except (BrokenPipeError, ConnectionResetError):
                pass
            return
        self.send_bytes(data, "text/html; charset=utf-8")

    def send_error_json(self, message, status=400):
        self.send_json({"error": message}, status)

    # ----- GET -----
    def do_GET(self):
        parsed = urlparse(self.path)
        path = unquote(parsed.path)
        qs = parse_qs(parsed.query)
        try:
            if path in ("/", "/index.html", "/古籍总览.html"):
                return self.serve_html()
            if path == "/favicon.ico":
                self.send_response(204)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            if path == "/api/stats":
                return self.send_json(STATS)
            if path == "/api/suggest":
                return self.api_suggest(qs)
            if path == "/api/search":
                return self.api_search(qs)
            if path == "/api/random":
                return self.api_random(qs)
            if path.startswith("/api/book/"):
                return self.api_book(path, qs)
            if path.startswith("/api/raw/"):
                return self.api_raw(path, qs)
            return self.send_error_json("接口不存在", 404)
        except (BrokenPipeError, ConnectionResetError):
            pass
        except Exception as exc:  # keep the local server alive and report a useful message
            qlog("[api-error]", path, repr(exc))
            try:
                self.send_error_json(f"服务内部错误：{exc}", 500)
            except Exception:
                pass

    def serve_html(self):
        if not HTML_PATH.exists():
            return self.send_bytes("<h1>未找到 古籍总览.html</h1>".encode("utf-8"), "text/html; charset=utf-8", 503)
        try:
            mtime = HTML_PATH.stat().st_mtime_ns
        except OSError:
            mtime = None
        with CACHE_LOCK:
            if mtime is not None and HTML_CACHE["mtime"] == mtime and HTML_CACHE["raw"] is not None:
                data, gz = HTML_CACHE["raw"], HTML_CACHE["gzip"]
            else:
                data = gz = None
        if data is None:
            data = HTML_PATH.read_bytes()
            gz = gzip.compress(data, 6) if len(data) > 4096 else None
            if mtime is not None:
                with CACHE_LOCK:
                    HTML_CACHE["mtime"] = mtime
                    HTML_CACHE["raw"] = data
                    HTML_CACHE["gzip"] = gz
        return self.send_html_gzip(data, gz)

    def api_suggest(self, qs):
        q = (qs.get("q", [""])[0] or "").strip()
        limit = max(1, min(12, int(qs.get("limit", ["7"])[0] or 7)))
        if not q:
            return self.send_json({"q": q, "items": []})
        qc = WS_RE.sub("", q).lower()
        exact, starts, contains = [], [], []
        for b in BOOKS.values():
            tl = b["title"].lower()
            if tl == qc:
                exact.append(b)
            elif tl.startswith(qc):
                starts.append(b)
            elif qc in tl:
                contains.append(b)
        starts.sort(key=lambda b: (len(b["title"]), b["chars"]))
        contains.sort(key=lambda b: (len(b["title"]), b["chars"]))
        items = (exact + starts + contains)[:limit]
        self.send_json({"q": q, "items": [standard_book_card(b) for b in items]})

    def api_search(self, qs):
        t0 = time.time()
        q = (qs.get("q", [""])[0] or "").strip()
        root = (qs.get("root", [""])[0] or "").strip()
        try:
            page = max(1, int(qs.get("page", ["1"])[0] or 1))
        except ValueError:
            page = 1
        try:
            size = max(1, min(30, int(qs.get("size", ["12"])[0] or 12)))
        except ValueError:
            size = 12
        if not q:
            return self.send_json({"q": q, "root": root, "page": 1, "page_size": size, "total": 0, "title_total": 0,
                                   "title_hits": [], "results": [], "elapsed_ms": 1, "units": [], "truncated": False})
        units, tokens = parse_query(q)
        if not units or not tokens:
            return self.send_json({"q": q, "root": root, "page": 1, "page_size": size, "total": 0, "title_total": 0,
                                   "title_hits": [], "results": [], "elapsed_ms": int((time.time() - t0) * 1000), "units": [], "truncated": False})
        cache_key = (q, root, page, size)
        with CACHE_LOCK:
            cached = SEARCH_CACHE.get(cache_key)
            if cached is not None:
                SEARCH_CACHE.move_to_end(cache_key)
                return self.send_json(cached)

        conn = db_connect()
        try:
            expr = fts_expression(tokens)
            try:
                rows = conn.execute("SELECT rowid FROM search_fts WHERE search_fts MATCH ?", (expr,)).fetchall()
                cand_ids = [r[0] for r in rows if r[0] in BOOKS]
            except sqlite3.OperationalError as exc:
                qlog("[fts-error]", q, expr, repr(exc))
                cand_ids = []
            if root:
                cand_ids = [bid for bid in cand_ids if BOOKS[bid]["root"] == root]

            hard_units = [u for u in units if CJK_FULL_RE.match(u) and len(u) >= 3]
            if hard_units and cand_ids:
                cand_ids = verify_hard_units(cand_ids, hard_units)

            title_hits, title_total = title_hits_for(q, units, root, limit=12)

            qc = WS_RE.sub("", q).lower()
            def rank_key(bid):
                b = BOOKS[bid]
                tl = b["title"].lower()
                if tl == qc:
                    ts = 0
                elif qc and qc in tl:
                    ts = 1
                elif any(u in tl for u in units):
                    ts = 2
                else:
                    ts = 3
                return (ts, b["chars"], b["id"])
            cand_ids.sort(key=rank_key)
            total = len(cand_ids)
            start = (page - 1) * size
            page_ids = cand_ids[start:start + size]
            results = []
            for bid in page_ids:
                b = BOOKS[bid]
                scan = cached_scan(conn, bid, units)
                item = standard_book_card(b)
                item.update({"count": scan["count"], "section_seq": scan["section_seq"],
                             "section_title": scan["section_title"], "snippet": scan["snippet"]})
                results.append(item)
            payload = {
                "q": q, "root": root, "page": page, "page_size": size,
                "total": total, "title_total": title_total,
                "title_hits": [standard_book_card(b) for b in title_hits],
                "results": results, "units": units,
                "elapsed_ms": max(1, int((time.time() - t0) * 1000)),
                "truncated": False,
            }
        finally:
            conn.close()
        with CACHE_LOCK:
            SEARCH_CACHE[cache_key] = payload
            SEARCH_CACHE.move_to_end(cache_key)
            while len(SEARCH_CACHE) > 40:
                SEARCH_CACHE.popitem(last=False)
        self.send_json(payload)

    def api_random(self, qs):
        root = (qs.get("root", [""])[0] or "").strip()
        curated = qs.get("curated", [""])[0] in ("1", "true", "yes")
        try:
            exclude = int(qs.get("exclude", ["0"])[0] or 0)
        except ValueError:
            exclude = 0
        conn = db_connect()
        try:
            bid = None
            if curated:
                pool = []
                for t in CURATED_TITLES:
                    ids = TITLE_INDEX.get(t, [])
                    for i in ids:
                        if (not root or BOOKS[i]["root"] == root) and i != exclude:
                            pool.append(i)
                    if pool:
                        # keep the first curated title that exists, with its editions
                        break
                if pool:
                    bid = pool[int(time.time() * 1000) % len(pool)]
            if bid is None:
                row = conn.execute(
                    "SELECT id FROM books WHERE id != ? AND (? = '' OR root = ?) ORDER BY RANDOM() LIMIT 1",
                    (exclude, root, root),
                ).fetchone()
                bid = row["id"] if row else None
            if bid is None or bid not in BOOKS:
                return self.send_error_json("未找到书籍", 404)
            b = BOOKS[bid]
            excerpt, sec_title, sec_seq = book_excerpt(conn, bid, 190)
            item = standard_book_card(b)
            item.update({"excerpt": excerpt, "section_title": sec_title, "section_seq": sec_seq})
            self.send_json(item)
        finally:
            conn.close()

    def api_book(self, path, qs):
        rest = path[len("/api/book/"):].strip("/").split("/")
        try:
            bid = int(rest[0])
        except (ValueError, IndexError):
            return self.send_error_json("书籍编号无效", 400)
        if bid not in BOOKS:
            return self.send_error_json("未找到这本书", 404)
        b = BOOKS[bid]
        if len(rest) >= 2 and rest[1] == "search":
            return self.api_book_search(bid, qs)
        conn = db_connect()
        try:
            metas = section_meta(conn, bid)
            if len(rest) >= 3 and rest[1] == "section":
                try:
                    seq = int(rest[2])
                except ValueError:
                    return self.send_error_json("章节编号无效", 400)
                req_seq = seq
            else:
                try:
                    req_seq = int(qs.get("section", ["0"])[0] or 0)
                except ValueError:
                    req_seq = 0
            total_sec = len(metas)
            req_seq = max(0, min(req_seq, max(0, total_sec - 1)))
            row = conn.execute("SELECT seq,title,chars,content FROM sections WHERE book_id=? AND seq=?", (bid, req_seq)).fetchone()
            if not row:
                return self.send_error_json("未找到该章节", 404)
            section = {"seq": row["seq"], "title": row["title"], "chars": row["chars"], "content": row["content"]}
            if len(rest) >= 3:
                return self.send_json({"book_id": bid, "section": section, "total_sections": total_sec})
            payload = {"book": public_book(b), "sections": metas, "section": section, "total_sections": total_sec}
            self.send_json(payload)
        finally:
            conn.close()

    def api_book_search(self, bid, qs):
        t0 = time.time()
        q = (qs.get("q", [""])[0] or "").strip()
        units, _ = parse_query(q)
        if not units:
            return self.send_json({"q": q, "matches": [], "match_count": 0, "occurrence_count": 0, "elapsed_ms": 1, "truncated": False, "units": []})
        cache_key = ("booksearch", bid, tuple(units))
        with CACHE_LOCK:
            cached = SCAN_CACHE.get(cache_key)
            if cached is not None:
                SCAN_CACHE.move_to_end(cache_key)
                return self.send_json(cached)
        conn = db_connect()
        try:
            matches = []
            total_occ = 0
            match_count = 0
            truncated = False
            for row in conn.execute("SELECT seq,title,content FROM sections WHERE book_id=? ORDER BY seq", (bid,)):
                seq, title, content = row["seq"], row["title"], row["content"]
                occ = 0
                for u in units:
                    occ += content.count(u)
                if not occ:
                    continue
                match_count += 1
                total_occ += occ
                if len(matches) < 100:
                    best_pos, best_u = None, None
                    for u in units:
                        p = content.find(u)
                        if p != -1 and (best_pos is None or p < best_pos):
                            best_pos, best_u = p, u
                    start = max(0, best_pos - 42)
                    end = min(len(content), best_pos + len(best_u) + 82)
                    raw = WS_RE.sub(" ", content[start:end]).strip()
                    snippet = ("…" if start > 0 else "") + raw + ("…" if end < len(content) else "")
                    matches.append({"seq": seq, "title": title, "count": occ, "snippet": snippet})
                else:
                    truncated = True
            payload = {"q": q, "matches": matches, "match_count": match_count, "occurrence_count": total_occ,
                       "elapsed_ms": max(1, int((time.time() - t0) * 1000)), "truncated": truncated, "units": units}
        finally:
            conn.close()
        with CACHE_LOCK:
            SCAN_CACHE[cache_key] = payload
            SCAN_CACHE.move_to_end(cache_key)
            while len(SCAN_CACHE) > 3000:
                SCAN_CACHE.popitem(last=False)
        self.send_json(payload)

    def api_raw(self, path, qs):
        raw_id = path[len("/api/raw/"):].strip("/")
        try:
            bid = int(raw_id)
        except ValueError:
            return self.send_error_json("书籍编号无效", 400)
        b = BOOKS.get(bid)
        if not b:
            return self.send_error_json("未找到这本书", 404)
        # 全文一律由数据库中的分节正文重建
        conn = db_connect()
        try:
            data = rebuild_book_text(conn, bid).encode("utf-8")
        finally:
            conn.close()
        if not data:
            return self.send_error_json("未找到原文", 404)
        extra = {}
        if qs.get("download", [""])[0] in ("1", "true", "yes"):
            extra["Content-Disposition"] = "attachment; filename*=UTF-8''" + quote(Path(b["path"]).name)
        self.send_bytes(data, "text/plain; charset=utf-8", extra=extra)


def standard_book_card(b):
    return {
        "id": b["id"], "path": b["path"], "title": b["title"], "root": b["root"],
        "category": b["category"], "dir_path": b["dir_path"],
        "size": b["size"], "chars": b["chars"], "sec_count": b["sec_count"],
        "author": b["author"], "dynasty": b["dynasty"], "summary": b["summary"],
    }


def find_free_port(start=8765, tries=40):
    import socket
    for port in range(start, start + tries):
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                s.bind(("127.0.0.1", port))
                return port
            except OSError:
                continue
    raise RuntimeError("找不到可用端口")


def main():
    try:
        sys.stdout.reconfigure(encoding="utf-8", line_buffering=True)
    except Exception:
        pass
    ap = argparse.ArgumentParser(description="殆知阁·古籍总览 本地服务")
    ap.add_argument("--port", type=int, default=8765)
    ap.add_argument("--no-browser", action="store_true")
    args = ap.parse_args()

    qlog("正在载入古籍目录与索引…")
    load_library()
    qlog(f"已载入 {STATS['total_books']:,} 部典籍 / {STATS['total_chars']/1e8:.2f} 亿字 / {STATS['total_bytes']/1024**3:.2f} GB")
    port = find_free_port(args.port)
    ThreadingHTTPServer.allow_reuse_address = True
    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    url = f"http://127.0.0.1:{port}/"
    qlog("=" * 56)
    qlog("  殆知阁 · 古籍总览 已启动")
    qlog(f"  {url}")
    qlog("  关闭此窗口或按 Ctrl+C 即可停止服务")
    qlog("=" * 56)
    if not args.no_browser:
        threading.Timer(0.7, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        qlog("\n正在停止服务…")
    finally:
        server.server_close()


if __name__ == "__main__":
    main()