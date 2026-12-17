#!/usr/bin/env python3
"""Render a Markdown report to a styled A4 PDF using headless Chrome (zero external deps).

Usage: render_pdf.py report.md [report.pdf]

Supports headings (#..####), paragraphs, bold/italic/code/links, ordered & unordered lists,
tables, blockquotes, fenced code blocks, horizontal rules, and `<!-- pagebreak -->` markers.
"""

import html
import re
import shutil
import subprocess
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
CSS_PATH = HERE / "report.css"

CHROME_CANDIDATES = [
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/Applications/Chromium.app/Contents/MacOS/Chromium",
    "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
    "google-chrome",
    "google-chrome-stable",
    "chromium",
    "chromium-browser",
]


def find_chrome() -> str:
    for c in CHROME_CANDIDATES:
        if Path(c).is_file() or shutil.which(c):
            return c
    sys.exit("No Chrome/Chromium/Edge binary found for PDF rendering.")


def inline(text: str) -> str:
    # Extract inline code spans first so markdown inside backticks isn't mangled.
    codes = []

    def stash_code(m):
        codes.append(f"<code>{html.escape(m.group(1))}</code>")
        return f"\x00CODE{len(codes) - 1}\x00"

    text = re.sub(r"`([^`]+)`", stash_code, text)
    text = html.escape(text, quote=False)
    text = re.sub(r"\[([^\]]+)\]\(([^)]+)\)", r'<a href="\2">\1</a>', text)
    text = re.sub(r"\*\*([^*]+)\*\*", r"<strong>\1</strong>", text)
    text = re.sub(r"(?<![*\w])\*([^*]+)\*(?!\*)", r"<em>\1</em>", text)
    for idx, snippet in enumerate(codes):
        text = text.replace(f"\x00CODE{idx}\x00", snippet)
    return text


def render_markdown(md: str) -> str:
    out, para, quote = [], [], []
    lines = md.splitlines()
    list_stack = []  # list of ("ul"|"ol", indent)

    def flush_para():
        if para:
            out.append(f"<p>{inline(' '.join(para))}</p>")
            para.clear()

    def flush_quote():
        if quote:
            out.append(f"<blockquote><p>{inline(' '.join(quote))}</p></blockquote>")
            quote.clear()

    def close_lists(to_depth=0):
        while len(list_stack) > to_depth:
            tag, _ = list_stack.pop()
            out.append(f"</{tag}>")

    i = 0
    while i < len(lines):
        line = lines[i]
        stripped = line.strip()

        if stripped == "<!-- pagebreak -->":
            flush_para()
            flush_quote()
            close_lists()
            out.append('<div class="page-break"></div>')
            i += 1
            continue

        if stripped.startswith("```"):
            flush_para()
            flush_quote()
            close_lists()
            code_lines = []
            i += 1
            while i < len(lines) and not lines[i].strip().startswith("```"):
                code_lines.append(lines[i])
                i += 1
            out.append(f"<pre><code>{html.escape(chr(10).join(code_lines))}</code></pre>")
            i += 1
            continue

        if not stripped:
            flush_para()
            flush_quote()
            i += 1
            continue

        if re.fullmatch(r"[-*_]{3,}", stripped):
            flush_para()
            flush_quote()
            close_lists()
            out.append("<hr>")
            i += 1
            continue

        if m := re.match(r"^(#{1,4})\s+(.*)", line):
            flush_para()
            flush_quote()
            close_lists()
            lvl = len(m.group(1))
            out.append(f"<h{lvl}>{inline(m.group(2).strip())}</h{lvl}>")
            i += 1
            continue

        if line.startswith(">"):
            flush_para()
            close_lists()
            quote.append(line.lstrip(">").strip())
            i += 1
            continue
        else:
            flush_quote()

        if stripped.startswith("|"):
            flush_para()
            close_lists()
            rows = []
            while i < len(lines) and lines[i].strip().startswith("|"):
                cells = [c.strip() for c in lines[i].strip().strip("|").split("|")]
                rows.append(cells)
                i += 1
            if rows:
                header = rows[0]
                body = [r for r in rows[1:] if not all(re.fullmatch(r":?-+:?", c) for c in r)]
                out.append("<table><thead><tr>" + "".join(f"<th>{inline(c)}</th>" for c in header) + "</tr></thead><tbody>")
                for r in body:
                    padded = r + [""] * max(0, len(header) - len(r))
                    out.append("<tr>" + "".join(f"<td>{inline(c)}</td>" for c in padded[:len(header)]) + "</tr>")
                out.append("</tbody></table>")
            continue

        m_ul = re.match(r"^( *)[-*]\s+(.*)", line)
        m_ol = re.match(r"^( *)\d+\.\s+(.*)", line)
        if m_ul or m_ol:
            flush_para()
            m = m_ul or m_ol
            tag = "ul" if m_ul else "ol"
            depth = len(m.group(1)) // 2 + 1
            while len(list_stack) > depth:
                t, _ = list_stack.pop()
                out.append(f"</{t}>")
            if len(list_stack) == depth and list_stack[-1][0] != tag:
                t, _ = list_stack.pop()
                out.append(f"</{t}>")
            while len(list_stack) < depth:
                out.append(f"<{tag}>")
                list_stack.append((tag, depth))
            out.append(f"<li>{inline(m.group(2))}</li>")
            i += 1
            continue

        if list_stack and line.startswith("  "):
            if out and out[-1].endswith("</li>"):
                out[-1] = out[-1][:-5] + " " + inline(stripped) + "</li>"
                i += 1
                continue

        close_lists()
        para.append(stripped)
        i += 1

    flush_para()
    flush_quote()
    close_lists()
    return "\n".join(out)


def render_pdf(src: Path, dst: Path, css_path: Path = CSS_PATH):
    md = src.read_text()
    m = re.search(r"^#\s+(.+)", md, re.M)
    title = html.escape(m.group(1).strip()) if m else "Agents Insights Report"
    css = css_path.read_text() if css_path.exists() else ""
    page = (
        f"<!doctype html><html><head><meta charset='utf-8'>"
        f"<title>{title}</title><style>{css}</style></head>"
        f"<body>{render_markdown(md)}</body></html>"
    )
    tmp_html = dst.with_suffix(".html")
    tmp_html.write_text(page)
    chrome = find_chrome()
    cmd = [
        chrome,
        "--headless=new",
        "--disable-gpu",
        "--no-pdf-header-footer",
        f"--print-to-pdf={dst.resolve()}",
        tmp_html.resolve().as_uri(),
    ]
    subprocess.run(cmd, check=True, capture_output=True)
    if not dst.exists() or dst.stat().st_size == 0:
        sys.exit("PDF was not produced")
    return dst


def main():
    if len(sys.argv) < 2:
        sys.exit("usage: render_pdf.py report.md [report.pdf]")
    src = Path(sys.argv[1])
    dst = Path(sys.argv[2]) if len(sys.argv) > 2 else src.with_suffix(".pdf")
    render_pdf(src, dst)
    print(dst)


if __name__ == "__main__":
    main()
