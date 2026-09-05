#!/usr/bin/env python3
"""Build an offline reader from the maintained Markdown and exact old design copies.
Optional dependency: python3 -m pip install -r scripts/requirements-docs.txt
"""
import argparse
import hashlib
import html
import json
from pathlib import Path
import re
import sys
from urllib.parse import unquote

try:
    import mistune
except ImportError:
    sys.exit('Optional documentation renderer missing: python3 -m pip install -r scripts/requirements-docs.txt')

ROOT = Path(__file__).resolve().parents[1]
D = ROOT / 'docs/design'
CSS = r'''
:root{--ink:#16293d;--muted:#586c80;--nav:#102337;--accent:#007e86;--rule:#dce4ea;--paper:#fff;--wash:#f3f6f8}
*{box-sizing:border-box}html{scroll-behavior:smooth}body{margin:0;color:var(--ink);background:var(--wash);font:16px/1.85 -apple-system,BlinkMacSystemFont,"Segoe UI","Noto Sans CJK SC","Microsoft YaHei",sans-serif}
nav{position:fixed;left:0;top:0;bottom:0;width:264px;background:var(--nav);color:#ecf3f6;padding:36px 22px;overflow:auto}
nav .brand{font-size:24px;letter-spacing:3px;font-weight:750;margin-bottom:6px}nav .edition{font-size:12px;color:#9db2c6;margin-bottom:30px}nav a{display:block;text-decoration:none;color:#d1dee9;padding:9px 10px;border-left:2px solid transparent;font-size:14px;line-height:1.5}nav a:hover,nav a:focus{background:#1a354c;color:#fff;border-color:#59c5c5}nav .note{margin-top:25px;border-top:1px solid #385064;padding-top:18px;font-size:12px;color:#a1b6c7}
main{margin-left:264px;padding:42px 46px;max-width:1570px}.hero{background:var(--nav);color:#fff;border-radius:14px;padding:44px 42px;margin:0 0 28px}.eyebrow{font-size:12px;letter-spacing:3px;color:#86d6d2}.hero h1{font-size:38px;line-height:1.35;margin:16px 0}.hero p{color:#cad8e2;max-width:820px}.stats{display:flex;flex-wrap:wrap;gap:28px;border-top:1px solid #355067;padding-top:22px;margin-top:24px}.stat strong{display:block;font-size:26px;color:#a0e1dc}.stat span{font-size:12px;color:#cbdae5}
.chapter{background:var(--paper);border:1px solid var(--rule);border-radius:12px;padding:30px 34px;margin-bottom:24px;scroll-margin-top:20px;overflow:hidden}.chapter>h1{font-size:28px;line-height:1.5;margin:8px 0 20px;border-bottom:3px solid var(--accent);padding-bottom:16px}h2{font-size:22px;line-height:1.55;margin:34px 0 13px}h3{font-size:18px;margin:24px 0 10px}p{margin:12px 0}a{color:var(--accent);text-decoration-thickness:1px;text-underline-offset:3px}strong{font-weight:700}code{font:0.87em/1.65 ui-monospace,SFMono-Regular,Consolas,"Liberation Mono",monospace;background:#edf2f5;border-radius:4px;padding:2px 5px;overflow-wrap:anywhere}pre{overflow:auto;border-radius:8px;background:#f1f5f7;border:1px solid #dce5eb;padding:18px 20px;font-size:14px;line-height:1.65;tab-size:4}pre code{padding:0;background:none;white-space:pre;overflow-wrap:normal}.table-scroll{overflow:auto;margin:18px 0}table{border-collapse:collapse;width:100%;font-size:14px;line-height:1.65}th{background:#eaf2f4;text-align:left;color:#173e4b;padding:12px 14px;font-weight:650}td{padding:11px 14px;border-bottom:1px solid var(--rule);vertical-align:top;min-width:120px}td:first-child{font-weight:550}tr:nth-child(even) td{background:#fafcfd}blockquote{border-left:4px solid var(--accent);padding:8px 20px;margin:20px 0;background:#f0f7f7}.source-ref{color:#647785;border-bottom:1px dotted #8ea0aa;cursor:help}.chapter-label{font-size:11px;letter-spacing:1px;color:#6b7f91;margin-bottom:12px}.raw-source{font-size:13px;white-space:pre-wrap;overflow-wrap:anywhere;max-height:75vh}details{border:1px solid var(--rule);border-radius:8px;margin:14px 0;padding:14px 18px}summary{cursor:pointer;font-weight:650;overflow-wrap:anywhere}.footer{padding:15px 6px 40px;color:var(--muted);font-size:13px}ul,ol{padding-left:24px}.callout{border-left:4px solid #dd9b38;background:#fff8ed;padding:16px 20px;margin:16px 0 28px;font-size:14px}
@media(max-width:1050px){nav{width:224px;padding:26px 14px}main{margin-left:224px;padding:26px 24px}.chapter{padding:24px}.hero{padding:30px}.hero h1{font-size:31px}}
@media(max-width:760px){nav{position:relative;width:auto;padding:23px 20px}.nav-links{display:grid;grid-template-columns:1fr 1fr;gap:2px}nav .edition{margin-bottom:15px}nav .note{margin-top:15px;padding-top:12px}main{margin:0;padding:16px 12px}.hero{padding:25px 23px;border-radius:10px}.hero h1{font-size:29px}.stats{gap:16px}.stat strong{font-size:23px}.chapter{padding:22px 18px}.chapter>h1{font-size:23px}h2{font-size:20px}td{min-width:160px}pre{padding:14px;font-size:12px}.chapter-label{word-break:break-all}}
@media print{nav{display:none}main{margin:0;padding:0;max-width:none}.hero{background:white;color:var(--ink);border-bottom:3px solid var(--accent);padding:0 0 20px}.hero p,.hero .eyebrow,.stat span,.stat strong{color:var(--ink)}.chapter{border:0;padding:0;break-before:page}.table-scroll{overflow:visible}pre{white-space:pre-wrap}td{min-width:0}details{display:none}.callout{background:white}}
'''


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', default='local/design-20260905/XRouter-Algorithm-Handbook-20260905.html')
    args = parser.parse_args()
    output = Path(args.output).resolve()
    output.parent.mkdir(parents=True, exist_ok=True)
    chapters = [D / 'README.md'] + sorted(p for p in D.glob('[0-9][0-9]_*.md'))
    refs = json.loads((D / 'reference/SOURCES.json').read_text())['files']
    mapping = {p.resolve(): f'chapter-{i:02}' for i, p in enumerate(chapters)}
    for i, item in enumerate(refs):
        mapping[(ROOT / item['copy']).resolve()] = f'reference-{i:02}'
    md = mistune.create_markdown(escape=True, plugins=['table', 'strikethrough'])
    nav, sections, manifest = [], [], []
    for i, p in enumerate(chapters):
        text = p.read_text()
        title = text.splitlines()[0].lstrip('# ').strip()
        ident = mapping[p.resolve()]
        nav.append(f'<a href="#{ident}">{html.escape(title.replace("XRouter 算法与实现手册", "阅读入口与版本边界"))}</a>')
        rendered = md(text)
        # Rewrite links to other chapters/reference files into offline anchors.
        # Non-embedded repository paths remain visibly marked source references.
        def link(match):
            target = html.unescape(match.group(1))
            label = match.group(2)
            if target.startswith(('https://', 'http://', 'mailto:')):
                return f'<a href="{html.escape(target, quote=True)}">{label}</a>'
            pathpart = unquote(target.split('#', 1)[0])
            resolved = (p.parent / pathpart).resolve() if pathpart else p.resolve()
            if resolved in mapping:
                return f'<a href="#{mapping[resolved]}">{label}</a>'
            return f'<span class="source-ref" title="完整源码包内：{html.escape(target, quote=True)}">{label} [源码包]</span>'
        rendered = re.sub(r'<a href="([^"]+)"[^>]*>(.*?)</a>', link, rendered, flags=re.S)
        rendered = rendered.replace('<table>', '<div class="table-scroll"><table>').replace('</table>', '</table></div>')
        sections.append(f'<section class="chapter" id="{ident}"><div class="chapter-label">SOURCE · {html.escape(str(p.relative_to(ROOT)))}</div>{rendered}</section>')
        manifest.append({'file': str(p.relative_to(ROOT)), 'sha256': hashlib.sha256(p.read_bytes()).hexdigest()})
    source_html = ['<section class="chapter" id="appendix"><h1>附录｜完整旧设计原文</h1><p>以下 33 个文件按原始字节保留并记录摘要。折叠内容是原文，不代表全部实现；正文 83 项对照给出当前状态。原文中的链接以原 Markdown 形式保留。</p>']
    for item in refs:
        p = ROOT / item['copy']
        source_html.append(f'<details id="{mapping[p.resolve()]}"><summary>{html.escape(item["copy"].replace("docs/design/reference/", ""))}</summary><p>SHA256: <code>{item["sha256"]}</code></p><pre class="raw-source">{html.escape(p.read_text())}</pre></details>')
    source_html.append('</section>')
    body = f'''<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>XRouter｜算法与实现手册 · 2026-09-05</title><style>{CSS}</style></head><body>
<nav aria-label="目录"><div class="brand">XROUTER</div><div class="edition">算法与实现手册 · 2026-09-05<br>离线阅读版</div><div class="nav-links">{''.join(nav)}<a href="#appendix">附录｜33 份旧设计原文</a></div><div class="note">当前行为 ≠ 完整目标<br>模拟测试 ≠ 真实模型效果<br>源码路径标记须在完整项目包内查看。</div></nav>
<main><header class="hero"><div class="eyebrow">ALGORITHM · IMPLEMENTATION · CONTINUITY</div><h1>把当前算法讲清楚，<br>把完整设计保留下来。</h1><p>从真实执行路径出发，解释选模、部署、多模型协作、Race 与预算。每个未完成目标单独说明，不用重写文档掩盖实现缺口。</p><div class="stats"><div class="stat"><strong>10</strong><span>主题章节</span></div><div class="stat"><strong>83</strong><span>旧能力逐项对照</span></div><div class="stat"><strong>16</strong><span>本地教学路由</span></div><div class="stat"><strong>33</strong><span>原设计文件保留</span></div></div></header><div class="callout">这份阅读版包含正文和旧设计原文。可直接离线打开；左侧目录跳转，浏览器页面查找可搜索正文。完整代码、测试记录、Git 提交和本地 AI 接手说明在配套项目 ZIP 中。</div>
{''.join(sections)}{''.join(source_html)}<footer class="footer">XRouter · 本次文档基于上传项目和保留历史源码。模型价率/先验样例不作为实时供应商信息。本地演练不产生真实模型调用费用。</footer></main>
<script>function openReference(){{const id=decodeURIComponent(location.hash.slice(1));const e=document.getElementById(id);if(e&&e.tagName==='DETAILS')e.open=true;}}window.addEventListener('hashchange',openReference);openReference();</script></body></html>'''
    output.write_text(body, encoding='utf-8')
    output.with_suffix('.sources.json').write_text(json.dumps({'renderer': 'mistune '+mistune.__version__, 'chapters': manifest, 'preserved_references': refs}, ensure_ascii=False, indent=2)+'\n')
    print(f'Wrote {output} ({output.stat().st_size:,} bytes), {len(chapters)} sections, {len(refs)} historical files')


if __name__ == '__main__':
    main()
