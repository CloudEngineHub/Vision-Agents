#!/usr/bin/env python3
"""Combine Happy Monday sections (Executive Summary, Firesheep, Growth Genie, Insights)
into one large styled A4 PDF via headless Chrome, with optional extra PDF appending via pypdf.

Usage:
  build_monday_pdf.py --product agents --date 2026-12-16 \
    --summary summary.md \
    --firesheep firesheep.md \
    --growth-genie growth-genie.md \
    --insights insights.md \
    --out happy-monday-agents-2026-12-16.pdf
"""

import argparse
import datetime as dt
import html
import subprocess
import sys
from pathlib import Path

AGENTS_INSIGHTS_SCRIPTS = Path(__file__).resolve().parents[2] / "agents-insights-report" / "scripts"
sys.path.insert(0, str(AGENTS_INSIGHTS_SCRIPTS))
import render_pdf as rp  # noqa: E402


PRODUCT_LABELS = {
    "agents": "Stream Agents",
    "video": "Stream Video",
    "chat": "Stream Chat",
    "activity-feeds": "Stream Activity Feeds",
    "moderation": "Stream Moderation",
}


def strip_leading_h1(md: str) -> str:
    lines = md.strip().splitlines()
    if lines and lines[0].startswith("# "):
        return "\n".join(lines[1:]).lstrip()
    return md.strip()


def build_html(product: str, date_str: str, sections: list[tuple[str, str, str]]) -> str:
    label = PRODUCT_LABELS.get(product, f"Stream {product.title()}")
    css = (AGENTS_INSIGHTS_SCRIPTS / "report.css").read_text()
    compact_css = """
    @page { size: A4; margin: 13mm 14mm; }
    body { font-size: 9.3pt; line-height: 1.4; }
    .cover-banner { padding: 13px 16px; margin-bottom: 12px; border-radius: 6px; }
    .cover-banner h1 { font-size: 16pt; margin: 0 0 3px 0; }
    .cover-banner p { font-size: 8.8pt; margin: 0; }
    h1 { font-size: 12pt; margin: 13px 0 4px 0; padding-bottom: 2px; border-bottom: 1.5px solid #1e293b; break-after: avoid; page-break-after: avoid; }
    h2 { font-size: 10pt; margin: 9px 0 4px 0; break-after: avoid; page-break-after: avoid; }
    p, li { margin: 3px 0; }
    ul, ol { margin: 3px 0 7px 0; padding-left: 17px; }
    table { width: 100%; border-collapse: collapse; margin: 5px 0 9px 0; font-size: 8.4pt; break-inside: avoid; page-break-inside: avoid; }
    tr { break-inside: avoid; page-break-inside: avoid; }
    th, td { padding: 4px 6px; vertical-align: top; }
    blockquote { margin: 5px 0 7px 0; padding: 5px 10px; font-size: 8.6pt; }
    .section-subtitle { color: #64748b; font-size: 8.2pt; margin: -2px 0 6px 0; break-after: avoid; page-break-after: avoid; }
    """

    body_parts = [
        f'<div class="cover-banner">'
        f"<h1>Happy Monday — {html.escape(label)}</h1>"
        f"<p>Weekly Executive Brief · {html.escape(date_str)} · Growth Genie · Ecosystem & Community · Firesheep</p>"
        f"</div>",
    ]

    for part, subtitle, md_text in sections:
        body_parts.append(f"<h1>{html.escape(part)}</h1>")
        if subtitle:
            body_parts.append(f'<p class="section-subtitle">{html.escape(subtitle)}</p>')
        body_parts.append(rp.render_markdown(strip_leading_h1(md_text)))

    return (
        f"<!doctype html><html><head><meta charset='utf-8'>"
        f"<title>Happy Monday — {html.escape(label)} ({html.escape(date_str)})</title>"
        f"<style>{css}\n{compact_css}</style></head><body>{''.join(body_parts)}</body></html>"
    )


def append_pdfs(base_pdf: Path, extra_pdfs: list[Path], out_pdf: Path):
    from pypdf import PdfWriter

    writer = PdfWriter()
    writer.append(str(base_pdf))
    for p in extra_pdfs:
        if p.exists():
            writer.append(str(p))
    with open(out_pdf, "wb") as f:
        writer.write(f)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--product", default="agents")
    ap.add_argument("--date", default=dt.date.today().isoformat())
    ap.add_argument("--summary")
    ap.add_argument("--firesheep")
    ap.add_argument("--growth-genie")
    ap.add_argument("--insights")
    ap.add_argument("--append-pdf", action="append", default=[], help="Optional extra PDFs to append at the end")
    ap.add_argument("--out", required=True)
    args = ap.parse_args()

    ordered = [
        ("Executive Summary", "Monday scorecard and top priorities", args.summary),
        ("Part 1 · Growth Genie", "Score trend and top 7 actions to improve AI visibility", args.growth_genie),
        ("Part 2 · Ecosystem & Community", "Competitor releases, Voice AI Reddit, and X pulse", args.insights),
        ("Part 3 · Firesheep", "Agent Experience (AX), skill benchmarks, and docs quality", args.firesheep),
    ]

    sections = []
    for title, subtitle, path_str in ordered:
        if path_str and Path(path_str).exists():
            text = Path(path_str).read_text().strip()
            if text:
                sections.append((title, subtitle, text))

    if not sections:
        sys.exit("No non-empty input markdown files provided.")

    out_pdf = Path(args.out)
    out_pdf.parent.mkdir(parents=True, exist_ok=True)
    html_path = out_pdf.with_suffix(".html")
    html_path.write_text(build_html(args.product, args.date, sections))

    chrome = rp.find_chrome()
    render_target = out_pdf if not args.append_pdf else out_pdf.with_name(out_pdf.stem + ".base.pdf")
    subprocess.run(
        [
            chrome,
            "--headless=new",
            "--disable-gpu",
            "--no-pdf-header-footer",
            f"--print-to-pdf={render_target.resolve()}",
            html_path.resolve().as_uri(),
        ],
        check=True,
        capture_output=True,
    )

    if args.append_pdf:
        append_pdfs(render_target, [Path(p) for p in args.append_pdf], out_pdf)
        render_target.unlink(missing_ok=True)

    if not out_pdf.exists() or out_pdf.stat().st_size == 0:
        sys.exit("Combined PDF was not produced.")
    print(out_pdf)


if __name__ == "__main__":
    main()
