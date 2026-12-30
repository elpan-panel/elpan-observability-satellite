#!/usr/bin/env python3

# This file is part of Elpan software.
#
# (c) PT Elpan Solusi Digital <https://elpan.io>
#
# For the full copyright and license information, please view the LICENSE file
# that was distributed with this source code.

"""A small Markdown-to-HTML converter for the published docs (publish.sh):
the subset these docs use (headings, paragraphs, lists with nesting and
code inside, fenced and indented code, tables, inline code, links, bold,
italic), no dependencies, a page that reads well on a phone.

usage: md2html.py SOURCE.md OUT.html TITLE [SRC=PAGE ...]

SRC=PAGE maps a repository file to the published page that renders it
(docs/deploy.md=guide.html): links between published docs stay on the
site; other links into the repository go to its GitHub page.
"""
import html
import os
import posixpath
import re
import sys

REPO = "https://github.com/elpan-panel/elpan-observability-satellite/blob/main/"

CSS = """
:root { color-scheme: light dark; }
body { font-family: system-ui, sans-serif; line-height: 1.5; max-width: 46em;
  margin: 0 auto; padding: 1em 16px 3em; overflow-wrap: break-word; }
pre { background: rgba(127,127,127,.12); padding: .7em .9em; overflow-x: auto;
  border-radius: 6px; font-size: .85em; line-height: 1.35; }
code { font-size: .9em; background: rgba(127,127,127,.12); padding: 0 .2em; border-radius: 3px; }
pre code { background: none; padding: 0; font-size: 1em; }
.table { overflow-x: auto; }
table { border-collapse: collapse; margin: .5em 0; }
th, td { border: 1px solid rgba(127,127,127,.4); padding: .3em .5em; text-align: left; vertical-align: top; }
h1, h2, h3 { line-height: 1.25; }
a { color: #1565c0; }
@media (prefers-color-scheme: dark) { a { color: #90caf9; } }
"""


def slug(text):
    """GitHub's heading anchors."""
    s = re.sub(r"<[^>]+>", "", text).strip().lower()
    s = re.sub(r"[^\w\- ]", "", s)
    return s.replace(" ", "-")


class Doc:
    def __init__(self, src, pages):
        self.src = src
        self.pages = pages

    # ---- inline ----

    def link(self, url):
        if re.match(r"^[a-z]+:", url) or url.startswith("#"):
            return url
        path, _, frag = url.partition("#")
        target = posixpath.normpath(posixpath.join(posixpath.dirname(self.src), path))
        if target in self.pages:
            out = self.pages[target]
        else:
            out = REPO + target
        return out + ("#" + frag if frag else "")

    def inline(self, text):
        codes = []

        def keep(s):
            codes.append(s)
            return "\x00%d\x00" % (len(codes) - 1)

        text = re.sub(r"`([^`]+)`", lambda m: keep("<code>%s</code>" % html.escape(m.group(1))), text)
        text = html.escape(text, quote=False)
        text = re.sub(r"\[([^\]]+)\]\(([^)\s]+)\)",
                      lambda m: keep('<a href="%s">' % html.escape(self.link(html.unescape(m.group(2))))) + m.group(1) + "</a>",
                      text)
        text = re.sub(r"&lt;(https?://[^&\s]+)&gt;", lambda m: keep('<a href="%s">%s</a>' % (m.group(1), m.group(1))), text)
        text = re.sub(r"(?<![\"=/\w])(https?://[^\s<)]+[^\s<).,;:])",
                      lambda m: keep('<a href="%s">%s</a>' % (m.group(1), m.group(1))), text)
        text = re.sub(r"\*\*(.+?)\*\*", r"<b>\1</b>", text)
        text = re.sub(r"(?<![\w*])\*(?!\s)(.+?)(?<!\s)\*(?![\w*])", r"<i>\1</i>", text)
        text = re.sub(r"(?<![\w_])_(?!\s)(.+?)(?<!\s)_(?![\w_])", r"<i>\1</i>", text)
        while "\x00" in text:
            text = re.sub(r"\x00(\d+)\x00", lambda m: codes[int(m.group(1))], text)
        return text

    # ---- blocks ----

    LIST = re.compile(r"^( *)([-*]|\d+\.) +(.*)$")

    def blocks(self, lines):
        out = []
        i = 0
        para = []

        def flush():
            if para:
                out.append("<p>%s</p>" % self.inline(" ".join(l.strip() for l in para)))
                para.clear()

        while i < len(lines):
            line = lines[i]
            if not line.strip():
                flush()
                i += 1
                continue
            m = re.match(r"^( *)(```+|~~~+)", line)
            if m:
                flush()
                ind, fence = len(m.group(1)), m.group(2)
                i += 1
                body = []
                while i < len(lines) and not lines[i].strip().startswith(fence):
                    body.append(lines[i][ind:] if lines[i][:ind].strip() == "" else lines[i])
                    i += 1
                i += 1
                out.append("<pre><code>%s</code></pre>" % html.escape("\n".join(body)))
                continue
            m = re.match(r"^(#{1,6}) +(.*?) *#*$", line)
            if m:
                flush()
                n, t = len(m.group(1)), self.inline(m.group(2))
                out.append('<h%d id="%s">%s</h%d>' % (n, slug(t), t, n))
                i += 1
                continue
            if line.lstrip().startswith("|") and i + 1 < len(lines) and re.match(r"^\s*\|[\s:|-]+\|\s*$", lines[i + 1]):
                flush()
                rows = []
                while i < len(lines) and lines[i].lstrip().startswith("|"):
                    rows.append(lines[i])
                    i += 1

                def cells(r):
                    r = r.strip().strip("|")
                    return [c.strip() for c in re.split(r"(?<!\\)\|", r)]

                h = "".join("<th>%s</th>" % self.inline(c) for c in cells(rows[0]))
                b = "".join("<tr>%s</tr>" % "".join("<td>%s</td>" % self.inline(c.replace("\\|", "|")) for c in cells(r))
                            for r in rows[2:])
                out.append('<div class="table"><table><tr>%s</tr>%s</table></div>' % (h, b))
                continue
            lm = self.LIST.match(line)
            if lm and (not para or lm.group(2) in "-*"):  # a bullet list may interrupt a paragraph
                flush()
                i = self.list(lines, i, out)
                continue
            if line.startswith("    ") and not para:
                body = []
                while i < len(lines) and (lines[i].startswith("    ") or not lines[i].strip()):
                    body.append(lines[i][4:])
                    i += 1
                while body and not body[-1].strip():
                    body.pop()
                out.append("<pre><code>%s</code></pre>" % html.escape("\n".join(body)))
                continue
            para.append(line)
            i += 1
        flush()
        return out

    def list(self, lines, i, out):
        m = self.LIST.match(lines[i])
        base = len(m.group(1))
        ordered = m.group(2)[0].isdigit()
        items = []
        while i < len(lines):
            m = self.LIST.match(lines[i])
            if not m or len(m.group(1)) != base or m.group(2)[0].isdigit() != ordered:
                break
            content = len(m.group(1)) + len(m.group(2)) + 1
            body = [m.group(3)]
            i += 1
            while i < len(lines):
                l = lines[i]
                if not l.strip():
                    # a blank line: the item goes on if the next line is indented under it
                    j = i + 1
                    while j < len(lines) and not lines[j].strip():
                        j += 1
                    if j < len(lines) and len(lines[j]) - len(lines[j].lstrip()) > base:
                        body.extend([""] * (j - i))
                        i = j
                        continue
                    break
                ind = len(l) - len(l.lstrip())
                lm = self.LIST.match(l)
                if lm and len(lm.group(1)) <= base:
                    break
                if ind <= base and not lm and not body[-1].strip() == "":
                    body.append(l.strip())  # a lazy continuation line
                    i += 1
                    continue
                if ind <= base:
                    break
                body.append(l[min(ind, content):] if ind >= content else l.strip())
                i += 1
            inner = self.blocks(body)
            if len(inner) == 1 and inner[0].startswith("<p>"):
                inner = [inner[0][3:-4]]
            elif inner and inner[0].startswith("<p>") and "" not in body:
                inner[0] = inner[0][3:-4]
            items.append("<li>%s</li>" % "\n".join(inner))
        tag = "ol" if ordered else "ul"
        out.append("<%s>%s</%s>" % (tag, "\n".join(items), tag))
        return i


def main():
    if len(sys.argv) < 4:
        sys.exit(__doc__)
    src, dst, title = sys.argv[1:4]
    pages = dict(a.split("=", 1) for a in sys.argv[4:])
    with open(src, encoding="utf-8") as f:
        lines = f.read().splitlines()
    rel = os.path.relpath(src).replace(os.sep, "/")
    body = "\n".join(Doc(rel, pages).blocks(lines))
    page = """<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s</title>
<style>%s</style></head>
<body>
<p><a href="./">Downloads</a></p>
%s
</body></html>
""" % (html.escape(title), CSS, body)
    with open(dst, "w", encoding="utf-8") as f:
        f.write(page)


if __name__ == "__main__":
    main()
