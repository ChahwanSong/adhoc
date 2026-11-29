---
name: html-report
description: Write a polished, self-contained single-file HTML report (inline CSS, light and dark mode, Korean-friendly fonts, print styles) saved to ~/reports so the adhoc Reports tab lists it and opens it in the browser. Use when results, findings or a status update should become a document a person reads.
argument-hint: <what the report covers>
---
[adhoc] HTML report workflow. The reader is busy and may be offline or behind a corporate proxy: the file must stand on its own and give the conclusion first.

## 1. Gather and verify
- Use only real material: the conversation, files, logs and command output. Read the sources yourself; never invent numbers, names, results or quotes. Mark inferences as such and say plainly when data is missing.
- Note where each fact comes from (file:line, command, URL as text) for the Appendix.

## 2. Where to save
- Save to `~/reports/<YYYY-MM-DD>-<slug>.html` (today's date; slug = 2-6 lowercase ASCII words joined by `-`, e.g. `~/reports/2026-11-30-gpu-node-audit.html`) unless the user or the brief names another path. Create `~/reports` if it is missing (`mkdir -p ~/reports`). Never overwrite an existing report: add `-2`, `-3`, ...
- Write it with the Write tool: adhoc registers every `.html` file written that way, and lists everything under `~/reports` and `reports/` in session directories, in its Reports tab (M-e), which opens it in the Windows browser.

## 3. Rules for the file
- One self-contained file: inline CSS in a single `<style>`, no external fonts, stylesheets, scripts, images, iframes or CDNs; no `http://` or `https://` resource URLs (plain-text links in the body are fine). Small images only as inline SVG or data URIs.
- No JavaScript unless interactivity is explicitly requested; the page must read fully without it.
- Light and dark mode through `prefers-color-scheme` (CSS variables, as in the template); readable on narrow screens; `@media print` styles that drop colors, keep tables whole and show link targets.
- Korean-friendly font stack (`"Malgun Gothic"`, `"Apple SD Gothic Neo"`, `"Noto Sans KR"` before the generic family) and `word-break: keep-all` so Hangul words do not break mid-word. Set `<html lang>` to the report's language.
- Semantic structure: one `<h1>`, `<section>`s with `<h2>`, real `<table>`s with `<th scope>`, `<code>`/`<pre>` for commands, paths and output. Escape `<`, `>` and `&` in any copied output.
- Structure, in this order: **Summary** (what happened, outcome, what needs a decision, in 3-6 bullets) → **Details** (evidence, analysis, tables) → **Appendix** (sources, raw output, method). Status badges use the classes `ok`, `warn` and `fail`.
- Write in the language of the request; keep code, identifiers, paths and commands unchanged.

## 4. Template
Copy it and replace every `{{...}}` placeholder; delete sections you do not need rather than leaving them empty.

```html
<!doctype html>
<html lang="ko">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{title}}</title>
<style>
:root {
  color-scheme: light dark;
  --bg: #ffffff; --fg: #1f2328; --muted: #59636e; --border: #d1d9e0;
  --panel: #f6f8fa; --accent: #0969da;
  --ok: #1a7f37; --warn: #9a6700; --fail: #cf222e;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #0d1117; --fg: #e6edf3; --muted: #9198a1; --border: #3d444d;
    --panel: #151b23; --accent: #4493f8;
    --ok: #3fb950; --warn: #d29922; --fail: #f85149;
  }
}
* { box-sizing: border-box; }
body {
  margin: 0 auto; max-width: 64rem; padding: 2rem 1.25rem 4rem;
  background: var(--bg); color: var(--fg);
  font: 16px/1.65 system-ui, -apple-system, "Segoe UI", "Malgun Gothic", "맑은 고딕",
    "Apple SD Gothic Neo", "Noto Sans KR", "Noto Sans CJK KR", sans-serif;
  word-break: keep-all; overflow-wrap: anywhere;
}
h1 { font-size: 1.9rem; line-height: 1.3; margin: 0 0 .25rem; }
h2 { font-size: 1.35rem; margin: 2.5rem 0 .75rem; padding-bottom: .3rem; border-bottom: 1px solid var(--border); }
h3 { font-size: 1.1rem; margin: 1.5rem 0 .5rem; }
.meta { color: var(--muted); margin: 0 0 1.5rem; }
.summary { background: var(--panel); border: 1px solid var(--border); border-left: 4px solid var(--accent);
  border-radius: 6px; padding: 1rem 1.25rem; }
.summary ul { margin: .25rem 0; padding-left: 1.25rem; }
a { color: var(--accent); }
code, pre { font-family: ui-monospace, "Cascadia Mono", "D2Coding", Consolas, "SFMono-Regular", Menlo, monospace;
  font-size: .9em; }
code { background: var(--panel); padding: .1em .35em; border-radius: 4px; }
pre { background: var(--panel); border: 1px solid var(--border); border-radius: 6px; padding: .75rem 1rem;
  overflow-x: auto; line-height: 1.45; word-break: normal; }
pre code { background: none; padding: 0; }
.table-wrap { overflow-x: auto; }
table { border-collapse: collapse; width: 100%; margin: .75rem 0; font-size: .95rem; }
th, td { border: 1px solid var(--border); padding: .45rem .7rem; text-align: left; vertical-align: top; }
th { background: var(--panel); }
td.num { text-align: right; font-variant-numeric: tabular-nums; }
.badge { display: inline-block; padding: 0 .5em; border-radius: 999px; font-size: .85em; font-weight: 600;
  border: 1px solid currentColor; }
.ok { color: var(--ok); } .warn { color: var(--warn); } .fail { color: var(--fail); }
details { margin: .5rem 0; }
summary { cursor: pointer; font-weight: 600; }
footer { margin-top: 3rem; color: var(--muted); font-size: .85rem; }
@media (max-width: 40rem) { body { padding: 1rem .9rem 3rem; font-size: 15px; } h1 { font-size: 1.5rem; } }
@media print {
  :root { --bg: #fff; --fg: #000; --muted: #444; --border: #999; --panel: #f3f3f3; --accent: #000; }
  body { max-width: none; padding: 0; font-size: 11pt; }
  a[href^="#"]::after { content: ""; }
  a::after { content: " (" attr(href) ")"; font-size: .85em; color: var(--muted); }
  h2, h3 { break-after: avoid; }
  table, pre, figure, .summary { break-inside: avoid; }
  details > *:not(summary) { display: block; }
  pre { white-space: pre-wrap; }
}
</style>
</head>
<body>
<header>
  <h1>{{title}}</h1>
  <p class="meta">{{YYYY-MM-DD}} · {{author or session}} · {{scope}}</p>
</header>

<section class="summary" id="summary">
  <h2>요약 (Summary)</h2>
  <ul>
    <li><strong>결론:</strong> {{one-sentence outcome}}</li>
    <li><span class="badge ok">OK</span> {{what went well}}</li>
    <li><span class="badge warn">주의</span> {{risk or open question}}</li>
    <li><strong>결정 필요:</strong> {{decision the reader must make, or "없음"}}</li>
  </ul>
</section>

<section id="details">
  <h2>상세 (Details)</h2>
  <h3>{{topic}}</h3>
  <p>{{evidence and analysis}}</p>
  <div class="table-wrap">
    <table>
      <thead><tr><th scope="col">{{item}}</th><th scope="col">{{status}}</th><th scope="col">{{value}}</th></tr></thead>
      <tbody>
        <tr><td>{{name}}</td><td><span class="badge fail">FAIL</span></td><td class="num">{{123}}</td></tr>
      </tbody>
    </table>
  </div>
  <pre><code>{{command and trimmed output}}</code></pre>
</section>

<section id="next">
  <h2>후속 조치 (Next steps)</h2>
  <ol><li>{{action, owner}}</li></ol>
</section>

<section id="appendix">
  <h2>부록 (Appendix)</h2>
  <details open><summary>출처 (Sources)</summary>
    <ul><li><code>{{file:line or command}}</code></li></ul>
  </details>
  <details><summary>원본 출력 (Raw output)</summary>
    <pre><code>{{raw output, escaped}}</code></pre>
  </details>
</section>

<footer>{{generated by / date}}</footer>
</body>
</html>
```

## 5. Check before you finish
- No `{{` placeholders remain; the Summary matches the Details.
- Nothing external loads: `grep -cE '(src|href)="(https?:)?//' <file>` prints 0.
- Reply with the saved path and the key message in 1-3 lines.

Report request:
$ARGUMENTS
