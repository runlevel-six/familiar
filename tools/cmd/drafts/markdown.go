// SPDX-License-Identifier: Apache-2.0

package main

import (
	"html"
	"net/url"
	"regexp"
	"strings"
)

// render turns the agent's Markdown into HTML for the owner's browser (D49).
// It is a small subset (headings, paragraphs, lists, block quotes, fenced
// code, tables, rules, and inline code, emphasis and links), and it is built
// so agent text can never become markup: every piece of text goes through
// html.EscapeString, raw HTML in the source is shown as text, and links are
// kept only for http and https. Anything it doesn't understand comes out as
// an escaped paragraph.
func render(src string) string {
	var b strings.Builder
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var para []string
	flush := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + inline(strings.Join(para, " ")) + "</p>\n")
			para = nil
		}
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			flush()
		case strings.HasPrefix(t, "```"):
			flush()
			fence := t[:strings.IndexFunc(t+"x", func(r rune) bool { return r != '`' })]
			lang := strings.TrimSpace(t[len(fence):])
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), fence); i++ {
				code = append(code, lines[i])
			}
			cls := ""
			if langRe.MatchString(lang) {
				cls = ` class="lang-` + lang + `"`
			}
			b.WriteString("<pre><code" + cls + ">" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>\n")
		case headingRe.MatchString(t):
			flush()
			m := headingRe.FindStringSubmatch(t)
			n := string(rune('0' + len(m[1])))
			b.WriteString("<h" + n + ">" + inline(m[2]) + "</h" + n + ">\n")
		case t == "---" || t == "***" || t == "___":
			flush()
			b.WriteString("<hr>\n")
		case strings.HasPrefix(t, ">"):
			flush()
			var q []string
			for ; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">"); i++ {
				q = append(q, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")))
			}
			i--
			b.WriteString("<blockquote>" + render(strings.Join(q, "\n")) + "</blockquote>\n")
		case strings.HasPrefix(t, "|") && i+1 < len(lines) && tableSepRe.MatchString(strings.TrimSpace(lines[i+1])):
			flush()
			head := cells(t)
			b.WriteString("<table>\n<thead><tr>")
			for _, c := range head {
				b.WriteString("<th>" + inline(c) + "</th>")
			}
			b.WriteString("</tr></thead>\n<tbody>\n")
			for i += 2; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|"); i++ {
				b.WriteString("<tr>")
				for _, c := range cells(strings.TrimSpace(lines[i])) {
					b.WriteString("<td>" + inline(c) + "</td>")
				}
				b.WriteString("</tr>\n")
			}
			i--
			b.WriteString("</tbody>\n</table>\n")
		case listRe.MatchString(line):
			flush()
			start := i
			for i < len(lines) && (listRe.MatchString(lines[i]) || (strings.TrimSpace(lines[i]) != "" && indent(lines[i]) > 0 && i > start)) {
				i++
			}
			b.WriteString(list(lines[start:i]))
			i--
		default:
			para = append(para, t)
		}
	}
	flush()
	return b.String()
}

var (
	langRe     = regexp.MustCompile(`^[A-Za-z0-9_+-]{1,20}$`)
	headingRe  = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*$`)
	tableSepRe = regexp.MustCompile(`^\|?(\s*:?-{3,}:?\s*\|)+\s*:?-{0,}:?\s*\|?$`)
	listRe     = regexp.MustCompile(`^(\s*)([-*+]|\d{1,9}[.)])\s+`)
)

func indent(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }

func cells(row string) []string {
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	var out []string
	for _, c := range strings.Split(row, "|") {
		out = append(out, strings.TrimSpace(c))
	}
	return out
}

// list renders list lines, nesting by indentation. Continuation lines (more
// indented, not a marker) join the previous item.
func list(lines []string) string {
	type item struct {
		text     string
		children []string
	}
	var b strings.Builder
	base := indent(lines[0])
	ordered := listRe.FindStringSubmatch(lines[0])[2]
	tag := "ul"
	if ordered != "-" && ordered != "*" && ordered != "+" {
		tag = "ol"
	}
	var items []item
	for _, l := range lines {
		m := listRe.FindStringSubmatch(l)
		if m != nil && indent(l) <= base {
			items = append(items, item{text: strings.TrimSpace(l[len(m[0]):])})
			continue
		}
		if len(items) == 0 {
			continue
		}
		last := &items[len(items)-1]
		if m != nil {
			last.children = append(last.children, l)
		} else if len(last.children) > 0 {
			last.children = append(last.children, l)
		} else {
			last.text += " " + strings.TrimSpace(l)
		}
	}
	b.WriteString("<" + tag + ">\n")
	for _, it := range items {
		b.WriteString("<li>" + inline(it.text))
		if len(it.children) > 0 {
			b.WriteString("\n" + list(it.children))
		}
		b.WriteString("</li>\n")
	}
	b.WriteString("</" + tag + ">\n")
	return b.String()
}

var (
	codeSpanRe = regexp.MustCompile("`+")
	linkRe     = regexp.MustCompile(`\[([^\]\n]{1,300})\]\(([^)\s]+)\)`)
	strongRe   = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	emRe       = regexp.MustCompile(`(^|[^\w*])[*_]([^*_\n]+)[*_]($|[^\w*])`)
)

// inline renders code spans, links, strong and emphasis in one line. Code
// spans are cut out first so nothing inside them is interpreted; everything
// else is escaped before any tag is added.
func inline(s string) string {
	var b strings.Builder
	for s != "" {
		loc := codeSpanRe.FindStringIndex(s)
		if loc == nil {
			b.WriteString(spans(s))
			break
		}
		ticks := s[loc[0]:loc[1]]
		end := strings.Index(s[loc[1]:], ticks)
		if end < 0 {
			b.WriteString(spans(s))
			break
		}
		b.WriteString(spans(s[:loc[0]]))
		b.WriteString("<code>" + html.EscapeString(strings.TrimSpace(s[loc[1]:loc[1]+end])) + "</code>")
		s = s[loc[1]+end+len(ticks):]
	}
	return b.String()
}

// spans handles links, strong and emphasis in text with no code spans.
func spans(s string) string {
	var b strings.Builder
	for s != "" {
		loc := linkRe.FindStringSubmatchIndex(s)
		if loc == nil {
			b.WriteString(emphasis(html.EscapeString(s)))
			break
		}
		b.WriteString(emphasis(html.EscapeString(s[:loc[0]])))
		text, href := s[loc[2]:loc[3]], s[loc[4]:loc[5]]
		if u, err := url.Parse(href); err == nil && len(href) <= 2000 && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
			b.WriteString(`<a href="` + html.EscapeString(u.String()) + `" rel="noopener noreferrer nofollow" target="_blank">` +
				emphasis(html.EscapeString(text)) + "</a>")
		} else {
			// Not an absolute web link (relative, javascript:, data:...): text only.
			b.WriteString(emphasis(html.EscapeString(text)) + " (" + html.EscapeString(href) + ")")
		}
		s = s[loc[1]:]
	}
	return b.String()
}

// emphasis adds strong and em to already-escaped text. The patterns only
// match * and _, which escaping leaves alone, and the captured text is
// already escaped.
func emphasis(escaped string) string {
	escaped = strongRe.ReplaceAllString(escaped, "<strong>$1</strong>")
	return emRe.ReplaceAllString(escaped, "$1<em>$2</em>$3")
}
