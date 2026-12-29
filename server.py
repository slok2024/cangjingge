# -*- coding: utf-8 -*-
"""殆知阁 · 古籍总览 —— 本地零依赖服务（Python 标准库 + SQLite FTS5）。

用法：双击「启动古籍库.bat」，或在命令行运行 `python server.py` / `server.exe`。
默认监听 0.0.0.0，允许局域网内其他设备访问；找不到数据库时自动打开配置页面。
"""
import os
import re
import sys
import json
import time
import gzip
import sqlite3
import socket
import argparse
import threading
import webbrowser
from pathlib import Path
from collections import OrderedDict
from concurrent.futures import ThreadPoolExecutor
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlparse, parse_qs, quote, unquote

if getattr(sys, "frozen", False):
    BASE = Path(sys.executable).resolve().parent
else:
    BASE = Path(__file__).resolve().parent

# ---------------- 嵌入式配置页面 ----------------
SETUP_HTML = r"""<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width,initial-scale=1.0">
<title>古籍总览 · 数据库配置</title>
<style>
:root{color-scheme:light dark;--bg:#f5f0e8;--card:#fff;--text:#2c2416;--muted:#7a7265;--border:#d4c5a9;--accent:#8b5e3c;--ahover:#6b3f22;--ibg:#faf7f0;--danger:#c0392b}
@media(prefers-color-scheme:dark){:root{--bg:#1e1b16;--card:#2a2520;--text:#e0d8cc;--muted:#8a8070;--border:#3d3528;--accent:#c89b6e;--ahover:#e0b88a;--ibg:#252118;--danger:#e74c3c}}
*{box-sizing:border-box;margin:0;padding:0}
body{font:15px/1.6 "Segoe UI","Microsoft YaHei",sans-serif;background:var(--bg);color:var(--text);min-height:100vh;display:flex;align-items:center;justify-content:center;padding:24px}
.card{background:var(--card);border:1px solid var(--border);border-radius:12px;padding:32px;max-width:560px;width:100%;box-shadow:0 2px 12px rgba(0,0,0,.06)}
h1{font-size:22px;margin-bottom:4px}
h2{font-size:14px;color:var(--muted);font-weight:400;margin-bottom:24px}
h3{font-size:15px;margin:24px 0 12px}
p{color:var(--muted);margin-bottom:8px}
.db-row{display:flex;align-items:center;padding:10px 14px;border:1px solid var(--border);border-radius:8px;margin-bottom:8px;cursor:pointer;transition:background .15s}
.db-row:hover{background:var(--ibg)}
.db-row .head{flex:1;min-width:0}
.db-row .name{font-weight:600;word-break:break-all;font-size:14px}
.db-row .meta{font-size:12px;color:var(--muted);margin-top:2px}
.db-row .arrow{color:var(--accent);font-size:18px;margin-left:12px}
.ir{display:flex;gap:8px}
input{flex:1;padding:10px 14px;border:1px solid var(--border);border-radius:8px;font-size:14px;background:var(--ibg);color:var(--text);outline:none}
input:focus{border-color:var(--accent)}
button{padding:10px 20px;background:var(--accent);color:#fff;border:none;border-radius:8px;cursor:pointer;font-size:14px;font-weight:600;white-space:nowrap}
button:hover{background:var(--ahover)}
button:disabled{opacity:.5}
#st{margin-top:16px;padding:10px 14px;border-radius:8px;font-size:13px;display:none}
#st.e{display:block;background:#fdecea;color:var(--danger)}
#st.i{display:block;background:#e8f4e8;color:#2d6a2d}
.emp{text-align:center;color:var(--muted);padding:16px;font-size:13px}
.ld{text-align:center;color:var(--muted);padding:8px;font-size:13px}
</style>
</head>
<body>
<div class="card">
<h1>&#x1F4DA; 古籍总览 &#xb7; Python &#x7248;</h1>
<h2>&#x6570;&#x636E;&#x5E93;&#x914D;&#x7F6E; &#x2014; &#x8BF7;&#x9009;&#x62E9;&#x6216;&#x6307;&#x5B9A;&#x53E4;&#x7C4D;&#x603B;&#x5E93;.sqlite &#x7684;&#x4F4D;&#x7F6E;</h2>
<h3>&#x1F50D; &#x9644;&#x8FD1;&#x627E;&#x5230;&#x7684;&#x6570;&#x636E;&#x5E93;</h3>
<div id="lst"><div class="ld">&#x6B63;&#x5728;&#x626B;&#x63CF;&#x2026;</div></div>
<h3>&#x1F4C2; &#x624B;&#x52A8;&#x6307;&#x5B9A;&#x8DEF;&#x5F84;</h3>
<div class="ir">
<input id="pth" type="text" placeholder="&#x4F8B;&#x5982;&#xFF1A;F:\&#x53E4;&#x4EE3;\&#x85CF;&#x7ECF;&#x9601;\&#x53E4;&#x7C4D;&#x603B;&#x5E93;.sqlite">
<button onclick="ld(document.getElementById('pth').value)">&#x52A0;&#x8F7D;</button>
</div>
<div id="st"></div>
<p style="margin-top:20px;font-size:12px;color:var(--muted)">
&#x63D0;&#x793A;&#xFF1A;&#x52A0;&#x8F7D;&#x6570;&#x636E;&#x5E93;&#x540E;&#x4F1A;&#x81EA;&#x52A8;&#x8DF3;&#x8F6C;&#x5230;&#x53E4;&#x7C4D;&#x603B;&#x89C8;&#x9996;&#x9875;&#x3002;&#x4E5F;&#x53EF;&#x4EE5;&#x4F7F;&#x7528; <code>--db</code> &#x547D;&#x4EE4;&#x884C;&#x53C2;&#x6570;&#x76F4;&#x63A5;&#x6307;&#x5B9A;&#x8DEF;&#x5F84;&#x3002;
</p>
</div>
<script>
var st=document.getElementById('st'),lst=document.getElementById('lst');
function sh(m,c){st.textContent=m;st.className=c;st.style.display='block';setTimeout(function(){st.style.display='none'},5000)}
function ld(p){if(!p){sh('\u8BF7\u8F93\u5165\u6570\u636E\u5E93\u8DEF\u5F84','e');return}
var b=document.querySelector('button');b.disabled=true;b.textContent='\u52A0\u8F7D\u4E2D\u2026';
fetch('/api/load-db?path='+encodeURIComponent(p)).then(function(r){return r.json()}).then(function(d){
if(d.ok){sh('\u6570\u636E\u5E93\u5DF2\u52A0\u8F7D\uFF0C\u6B63\u5728\u8DF3\u8F6C\u2026','i');setTimeout(function(){location.href='/'},600)}
else{sh('\u52A0\u8F7D\u5931\u8D25\uFF1A'+(d.error||'\u672A\u77E5\u9519\u8BEF'),'e');b.disabled=false;b.textContent='\u52A0\u8F7D'}
}).catch(function(e){sh('\u8BF7\u6C42\u5931\u8D25\uFF1A'+e.message,'e');b.disabled=false;b.textContent='\u52A0\u8F7D'})}
fetch('/api/scan-dbs').then(function(r){return r.json()}).then(function(d){
if(!d.dbs||d.dbs.length===0){lst.innerHTML='<div class="emp">\u672A\u5728\u9644\u8FD1\u76EE\u5F55\u627E\u5230 .sqlite \u6587\u4EF6\uFF0C\u8BF7\u624B\u52A8\u6307\u5B9A\u8DEF\u5F84</div>';return}
lst.innerHTML=d.dbs.map(function(x){var m=[];
if(x.size_mb!=null)m.push((x.size_mb/1).toFixed(0)+' MB');
if(x.type)m.push(x.type);
return '<div class="db-row" onclick="ld(\''+x.path.replace(/'/g,"\\'")+'\')"><div class="head"><div class="name">'+e(x.path)+'</div>'+(m.length?'<div class="meta">'+m.join(' \xb7 ')+'</div>':'')+'</div><div class="arrow">\u2192</div></div>'}).join('')
}).catch(function(err){lst.innerHTML='<div class="e">\u626B\u63CF\u5931\u8D25\uFF1A'+e(err.message)+'</div>'});
function e(s){return s.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;')}
</script>
</body>
</html>"""

# ---------------- 全局状态（可被 reload 更新） ----------------
DB_PATH = None         # 由 main() 或 /api/load-db 设置
HTML_PATH = None
BOOKS = {}
STATS = {}
META = {}
TITLE_INDEX = {}
VERIFY_CACHE = OrderedDict()
SECTION_META_CACHE = OrderedDict()
SCAN_CACHE = OrderedDict()
SEARCH_CACHE = OrderedDict()
HTML_CACHE = {"mtime": None, "raw": None, "gzip": None}
CACHE_LOCK = threading.Lock()
VERIFY_POOL = None
_DB_GENERATION = 0
_THREAD_DB = threading.local()

CJK_CLASS = r"\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff"
CJK_RUN_RE = re.compile(f"[{CJK_CLASS}]+")
UNIT_RE = re.compile(f"[{CJK_CLASS}]+|[A-Za-z0-9]{{2,}}")
CJK_FULL_RE = re.compile(f"^[{CJK_CLASS}]+$")
WS_RE = re.compile(r"\s+")
SYN_TITLE_RE = re.compile(r"^(?:卷首|第 \d+ 节|.* · \d+)$")

CURATED_TITLES = [
    "资治通鉴", "史记", "文心雕龙", "论语", "红楼梦", "伤寒论",
    "道德经", "庄子", "全唐诗", "本草纲目", "三国演义", "世说新语",
]


def qlog(*a):
    print(*a, flush=True)


# ---------------- 数据库扫描 ----------------

def scan_sqlite_files(base_dir):
    """在 base_dir 及其上级目录（最多 3 层）中扫描所有 .sqlite 文件。"""
    out = []
    seen = set()
    d = Path(base_dir).resolve()
    for _ in range(4):
        try:
            for entry in sorted(d.iterdir()):
                if entry.is_file() and entry.suffix.lower() == ".sqlite":
                    fp = str(entry)
                    if fp in seen:
                        continue
                    seen.add(fp)
                    size_mb = entry.stat().st_size / (1024 * 1024)
                    m = {"path": fp, "size_mb": size_mb}
                    m["type"] = "古籍总库" if entry.name == "古籍总库.sqlite" else "SQLite 数据库"
                    out.append(m)
        except OSError:
            pass
        parent = d.parent
        if parent == d:
            break
        d = parent
    return out


def locate_db(base_dir, name="古籍总库.sqlite"):
    """在 base_dir 及上级目录中查找指定数据库，返回首个匹配路径或 None。"""
    d = Path(base_dir).resolve()
    for _ in range(4):
        p = d / name
        if p.is_file():
            return str(p)
        parent = d.parent
        if parent == d:
            break
        d = parent
    return None


# ---------------- 数据加载 ----------------

def load_library(db_path=None):
    """载入书目索引。设置全局 BOOKS / STATS / META / TITLE_INDEX。"""
    global BOOKS, STATS, META, TITLE_INDEX, VERIFY_CACHE
    global SECTION_META_CACHE, SCAN_CACHE, SEARCH_CACHE
    global VERIFY_POOL, _DB_GENERATION, DB_PATH

    if db_path is None:
        db_path = DB_PATH
    if not db_path or not Path(db_path).exists():
        raise FileNotFoundError(f"未找到数据库：{db_path}")

    DB_PATH = db_path
    conn = sqlite3.connect(str(db_path))
    conn.row_factory = sqlite3.Row
    try:
        META.clear()
        for row in conn.execute("SELECT key,value FROM meta"):
            try:
                META[row["key"]] = json.loads(row["value"])
            except Exception:
                META[row["key"]] = row["value"]

        BOOKS.clear()
        TITLE_INDEX.clear()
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

    # 清空缓存 & 重建线程池
    with CACHE_LOCK:
        VERIFY_CACHE.clear()
        SECTION_META_CACHE.clear()
        SCAN_CACHE.clear()
        SEARCH_CACHE.clear()
        HTML_CACHE["mtime"] = None
        HTML_CACHE["raw"] = None
        HTML_CACHE["gzip"] = None

    _DB_GENERATION += 1
    if VERIFY_POOL is not None:
        VERIFY_POOL.shutdown(wait=False)
    VERIFY_POOL = ThreadPoolExecutor(max_workers=min(12, (os.cpu_count() or 4)), thread_name_prefix="verify")


def is_db_loaded():
    return DB_PATH is not None and len(BOOKS) > 0


# ---------------- 复核相关 ----------------

def _verify_conn():
    gen = getattr(_THREAD_DB, "gen", -1)
    conn = getattr(_THREAD_DB, "conn", None)
    if conn is None or gen != _DB_GENERATION:
        if conn:
            try:
                conn.close()
            except Exception:
                pass
        conn = sqlite3.connect(str(DB_PATH), timeout=60)
        conn.execute("PRAGMA query_only=ON")
        conn.execute("PRAGMA cache_size=-16384")
        conn.execute("PRAGMA temp_store=MEMORY")
        try:
            conn.execute("PRAGMA mmap_size=6442450944")
        except sqlite3.Error:
            pass
        _THREAD_DB.conn = conn
        _THREAD_DB.gen = _DB_GENERATION
    return conn


def _verify_book(bid, hard_units):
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


# ---------------- 工具函数 ----------------

def db_connect():
    conn = sqlite3.connect(str(DB_PATH), timeout=30)
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA query_only=ON")
    conn.execute("PRAGMA temp_store=MEMORY")
    conn.execute("PRAGMA cache_size=-40000")
    return conn


def rebuild_book_text(conn, bid):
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


def collapse(s):
    return WS_RE.sub(" ", s).strip()


def parse_query(q):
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


def standard_book_card(b):
    return {
        "id": b["id"], "path": b["path"], "title": b["title"], "root": b["root"],
        "category": b["category"], "dir_path": b["dir_path"],
        "size": b["size"], "chars": b["chars"], "sec_count": b["sec_count"],
        "author": b["author"], "dynasty": b["dynasty"], "summary": b["summary"],
    }


# ---------------- HTTP Handler ----------------

class Handler(BaseHTTPRequestHandler):
    server_version = "DaizhigeLocal/2.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):
        pass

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

    def send_error_json(self, message, status=400):
        self.send_json({"error": message}, status)

    def accepts_gzip(self):
        return "gzip" in (self.headers.get("Accept-Encoding", "") or "").lower()

    def send_html_gzip(self, data, gz, ctype="text/html; charset=utf-8"):
        if gz is not None and self.accepts_gzip():
            self.send_response(200)
            self.send_header("Content-Type", ctype)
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
        self.send_bytes(data, ctype)

    def require_store(self):
        if not is_db_loaded():
            self.send_error_json("数据库尚未加载，请先打开配置页面选择数据库", 503)
            return False
        return True

    # ----- GET -----
    def do_GET(self):
        parsed = urlparse(self.path)
        path = unquote(parsed.path)
        qs = parse_qs(parsed.query)
        try:
            # 管理与配置接口（无需数据库）
            if path == "/setup.html":
                return self.serve_setup()
            if path == "/api/scan-dbs":
                return self.api_scan_dbs()
            if path == "/api/load-db":
                return self.api_load_db(qs)

            # 首页：数据库未加载时跳转到配置页
            if path in ("/", "/index.html", "/古籍总览.html"):
                if not is_db_loaded():
                    self.send_response(302)
                    self.send_header("Location", "/setup.html")
                    self.end_headers()
                    return
                return self.serve_html()

            # 以下接口需要数据库已加载
            if path == "/favicon.ico":
                self.send_response(204)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            if not self.require_store():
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
        except Exception as exc:
            qlog("[api-error]", path, repr(exc))
            try:
                self.send_error_json(f"服务内部错误：{exc}", 500)
            except Exception:
                pass

    # ----- 配置页面 -----

    def serve_setup(self):
        data = SETUP_HTML.encode("utf-8")
        gz = gzip.compress(data, 6) if len(data) > 4096 else None
        self.send_html_gzip(data, gz)

    def api_scan_dbs(self):
        dbs = scan_sqlite_files(BASE)
        self.send_json({"dbs": dbs})

    def api_load_db(self, qs):
        path = (qs.get("path", [""])[0] or "").strip()
        if not path:
            return self.send_error_json("缺少 path 参数")
        if not Path(path).exists():
            return self.send_error_json(f"数据库文件不存在：{path}", 404)

        global DB_PATH, HTML_PATH
        qlog("正在载入数据库：" + path)
        try:
            load_library(path)
        except Exception as e:
            return self.send_error_json(f"载入数据库失败：{e}", 500)

        # 更新 HTML_PATH：数据库所在目录下的 古籍总览.html
        db_dir = Path(path).parent
        candidate = db_dir / "古籍总览.html"
        if candidate.is_file():
            HTML_PATH = str(candidate)

        qlog(f"数据库已加载：{STATS['total_books']:,} 部典籍 / {STATS['total_chars']/1e8:.2f} 亿字 / {STATS['total_bytes']/1024**3:.2f} GB")
        self.send_json({"ok": "数据库已加载"})

    # ----- 首页 -----

    def serve_html(self):
        if not HTML_PATH or not Path(HTML_PATH).exists():
            return self.send_bytes("<h1>未找到 古籍总览.html</h1>".encode("utf-8"), "text/html; charset=utf-8", 503)
        try:
            mtime = Path(HTML_PATH).stat().st_mtime_ns
        except OSError:
            mtime = None
        with CACHE_LOCK:
            if mtime is not None and HTML_CACHE["mtime"] == mtime and HTML_CACHE["raw"] is not None:
                data, gz = HTML_CACHE["raw"], HTML_CACHE["gzip"]
            else:
                data = gz = None
        if data is None:
            data = Path(HTML_PATH).read_bytes()
            gz = gzip.compress(data, 6) if len(data) > 4096 else None
            if mtime is not None:
                with CACHE_LOCK:
                    HTML_CACHE["mtime"] = mtime
                    HTML_CACHE["raw"] = data
                    HTML_CACHE["gzip"] = gz
        return self.send_html_gzip(data, gz)

    # ----- API -----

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

            hard_units = [u for u in units if CJK_FULL_RE.match(u) and len(u) >= 3]
            if hard_units and cand_ids:
                cand_ids = verify_hard_units(cand_ids, hard_units)

            if root:
                cand_ids = [bid for bid in cand_ids if BOOKS[bid]["root"] == root]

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


# ---------------- 主入口 ----------------

def find_free_port(host="0.0.0.0", start=8765, tries=40):
    for port in range(start, start + tries):
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            try:
                s.bind((host, port))
                return port
            except OSError:
                continue
    raise RuntimeError("找不到可用端口")


def main():
    global DB_PATH, HTML_PATH

    try:
        sys.stdout.reconfigure(encoding="utf-8", line_buffering=True)
    except Exception:
        pass

    ap = argparse.ArgumentParser(description="殆知阁·古籍总览 本地服务")
    ap.add_argument("--port", type=int, default=8765, help="监听端口（默认 8765）")
    ap.add_argument("--bind", type=str, default="0.0.0.0", help="监听地址：0.0.0.0 允许局域网访问，127.0.0.1 仅限本机")
    ap.add_argument("--db", type=str, default="", help="指定古籍总库.sqlite 的完整路径")
    ap.add_argument("--no-browser", action="store_true", help="不自动打开浏览器")
    args = ap.parse_args()

    # 定位数据库
    db_path = args.db.strip() if args.db else None
    if not db_path:
        db_path = locate_db(BASE)
    if not db_path:
        qlog(f"未找到 古籍总库.sqlite（已查找 {BASE} 及其上级目录）。")
        qlog("进入数据库配置模式…")
        DB_PATH = None
        HTML_PATH = None
        run_setup_mode(args.bind, args.port, args.no_browser)
        return

    # 定位 HTML
    db_dir = Path(db_path).parent
    html_candidate = db_dir / "古籍总览.html"
    if html_candidate.is_file():
        HTML_PATH = str(html_candidate)
    else:
        HTML_PATH = str(BASE / "古籍总览.html")

    DB_PATH = db_path

    # 加载
    qlog("正在载入古籍目录与索引…")
    load_library()
    qlog(f"已载入 {STATS['total_books']:,} 部典籍 / {STATS['total_chars']/1e8:.2f} 亿字 / {STATS['total_bytes']/1024**3:.2f} GB")

    # 启动
    run_normal_mode(args.bind, args.port, args.no_browser)


def run_normal_mode(bind_addr, start_port, no_browser):
    port = find_free_port(bind_addr, start_port)
    ThreadingHTTPServer.allow_reuse_address = True
    server = ThreadingHTTPServer((bind_addr, port), Handler)
    url = f"http://127.0.0.1:{port}/"
    host_display = "本机及局域网" if bind_addr == "0.0.0.0" else "仅本机"
    qlog("=" * 56)
    qlog("  殆知阁 · 古籍总览 已启动（Python 版）")
    qlog(f"  {url}")
    qlog(f"  监听地址：{bind_addr}  |  可用范围：{host_display}")
    qlog("  关闭此窗口或按 Ctrl+C 即可停止服务")
    qlog("=" * 56)
    if not no_browser:
        threading.Timer(0.7, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        qlog("\n正在停止服务…")
    finally:
        server.server_close()
        if VERIFY_POOL:
            VERIFY_POOL.shutdown(wait=False)


def run_setup_mode(bind_addr, start_port, no_browser):
    port = find_free_port(bind_addr, start_port)
    ThreadingHTTPServer.allow_reuse_address = True
    server = ThreadingHTTPServer((bind_addr, port), Handler)
    url = f"http://127.0.0.1:{port}/setup.html"
    qlog("=" * 56)
    qlog("  殆知阁 · 古籍总览 — 数据库配置（Python 版）")
    qlog(f"  {url}")
    qlog("  请在浏览器中选择数据库文件")
    qlog("=" * 56)
    if not no_browser:
        threading.Timer(0.7, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        qlog("\n正在停止服务…")
    finally:
        server.server_close()
        if VERIFY_POOL:
            VERIFY_POOL.shutdown(wait=False)


if __name__ == "__main__":
    main()