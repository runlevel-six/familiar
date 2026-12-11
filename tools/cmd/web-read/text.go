// SPDX-License-Identifier: Apache-2.0

package main

import (
	"html"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HTML to text with the standard library only (T8: no dependencies). Not a
// browser: it keeps what a reader needs (headings, paragraphs, lists, code,
// table cells, link texts) and drops what a page runs or styles with. The
// result is untrusted text either way; this only makes it shorter.

type link struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// Elements whose content is never text.
var skipContent = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "svg": true,
	"math": true, "iframe": true, "object": true, "canvas": true, "select": true, "button": true, "head": true}

// Elements that start a new line.
var blockElems = map[string]bool{"p": true, "div": true, "section": true, "article": true, "main": true, "header": true,
	"footer": true, "nav": true, "aside": true, "ul": true, "ol": true, "dl": true, "dt": true, "dd": true, "table": true,
	"tr": true, "blockquote": true, "figure": true, "figcaption": true, "form": true, "hr": true, "br": true,
	"details": true, "summary": true, "address": true, "pre": true}

const maxLinks = 80

// htmlToText returns the page's title, its text and its links (absolute
// https URLs only, resolved against base).
func htmlToText(src string, base *url.URL) (title, text string, links []link) {
	var b strings.Builder
	var titleB strings.Builder
	skip := "" // inside an element whose content is dropped
	inTitle := false
	pre := 0
	var aHref string
	var aText strings.Builder
	inA := false
	seen := map[string]bool{}

	emit := func(s string) {
		if inTitle {
			titleB.WriteString(s)
			return
		}
		if inA {
			aText.WriteString(s)
		}
		if pre > 0 {
			b.WriteString(s)
			return
		}
		// Collapse runs of whitespace into one space.
		for _, r := range s {
			if unicode.IsSpace(r) {
				if b.Len() > 0 {
					last, _ := utf8.DecodeLastRuneInString(b.String())
					if last != ' ' && last != '\n' {
						b.WriteByte(' ')
					}
				}
				continue
			}
			b.WriteRune(r)
		}
	}
	newline := func(n int) {
		s := strings.TrimRight(b.String(), " ")
		b.Reset()
		b.WriteString(s)
		have := len(s) - len(strings.TrimRight(s, "\n"))
		if len(s) == 0 {
			return
		}
		for i := have; i < n; i++ {
			b.WriteByte('\n')
		}
	}

	i := 0
	for i < len(src) {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			if skip == "" {
				emit(html.UnescapeString(src[i:]))
			}
			break
		}
		if lt > 0 && skip == "" {
			emit(html.UnescapeString(src[i : i+lt]))
		}
		i += lt
		rest := src[i:]
		switch {
		case strings.HasPrefix(rest, "<!--"):
			end := strings.Index(rest[4:], "-->")
			if end < 0 {
				i = len(src)
			} else {
				i += 4 + end + 3
			}
			continue
		case strings.HasPrefix(rest, "<![CDATA["):
			end := strings.Index(rest, "]]>")
			if end < 0 {
				i = len(src)
				continue
			}
			if skip == "" {
				emit(rest[9:end])
			}
			i += end + 3
			continue
		case strings.HasPrefix(rest, "<!") || strings.HasPrefix(rest, "<?"):
			end := strings.IndexByte(rest, '>')
			if end < 0 {
				i = len(src)
			} else {
				i += end + 1
			}
			continue
		}
		name, attrs, closing, n := parseTag(rest)
		if n == 0 { // a stray '<'
			if skip == "" {
				emit("<")
			}
			i++
			continue
		}
		i += n
		if skip != "" {
			if closing && name == skip {
				skip = ""
			}
			continue
		}
		switch {
		case name == "title" && !closing:
			// <title> sits in <head>, whose other content is dropped.
			end := strings.Index(strings.ToLower(src[i:]), "</title")
			if end >= 0 && titleB.Len() == 0 {
				titleB.WriteString(html.UnescapeString(src[i : i+end]))
			}
		case skipContent[name] && !closing:
			if name == "head" {
				// Keep scanning inside head only for <title>.
				end := strings.Index(strings.ToLower(src[i:]), "</head")
				if end >= 0 {
					head := src[i : i+end]
					if t := strings.Index(strings.ToLower(head), "<title"); t >= 0 && titleB.Len() == 0 {
						if gt := strings.IndexByte(head[t:], '>'); gt >= 0 {
							body := head[t+gt+1:]
							if e := strings.Index(strings.ToLower(body), "</title"); e >= 0 {
								titleB.WriteString(html.UnescapeString(body[:e]))
							}
						}
					}
					i += end
				}
				continue
			}
			skip = name
		case name == "pre":
			newline(2)
			if closing {
				pre = max(0, pre-1)
			} else {
				pre++
				b.WriteString("```\n")
				// As in HTML, a newline right after <pre> isn't content.
				if strings.HasPrefix(src[i:], "\r\n") {
					i += 2
				} else if strings.HasPrefix(src[i:], "\n") {
					i++
				}
				continue
			}
			s := strings.TrimRight(b.String(), "\n")
			b.Reset()
			b.WriteString(s)
			b.WriteString("\n```")
			newline(2)
		case len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6':
			newline(2)
			if !closing {
				b.WriteString(strings.Repeat("#", int(name[1]-'0')))
				b.WriteByte(' ')
			}
		case name == "li":
			if !closing {
				newline(1)
				b.WriteString("- ")
			}
		case name == "td" || name == "th":
			if !closing {
				emit(" | ")
			}
		case name == "img" && !closing:
			if alt := attrs["alt"]; alt != "" {
				emit(" [image: " + alt + "] ")
			}
		case name == "a":
			if !closing {
				inA, aHref = true, attrs["href"]
				aText.Reset()
			} else if inA {
				inA = false
				if u := resolveLink(base, aHref); u != "" && !seen[u] && len(links) < maxLinks {
					if t := strings.Join(strings.Fields(aText.String()), " "); t != "" {
						seen[u] = true
						links = append(links, link{Text: cut(t, 120), URL: u})
					}
				}
			}
		case blockElems[name]:
			newline(map[bool]int{true: 1, false: 2}[name == "br" || name == "tr" || name == "dt" || name == "dd"])
		}
	}
	text = strings.TrimSpace(squeezeBlankLines(b.String()))
	title = strings.Join(strings.Fields(titleB.String()), " ")
	return cut(title, 300), text, links
}

// parseTag reads the tag at the start of s ("<name attr=...>" or
// "</name>"): its lower-case name, attributes, whether it closes, and how
// many bytes it spans (0 if s isn't a tag).
func parseTag(s string) (name string, attrs map[string]string, closing bool, n int) {
	if len(s) < 2 {
		return "", nil, false, 0
	}
	j := 1
	if s[j] == '/' {
		closing = true
		j++
	}
	start := j
	for j < len(s) && (isAlnum(s[j]) || s[j] == '-' || s[j] == ':') {
		j++
	}
	if j == start || !isAlpha(s[start]) {
		return "", nil, false, 0
	}
	name = strings.ToLower(s[start:j])
	attrs = map[string]string{}
	for j < len(s) {
		for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r' || s[j] == '/') {
			j++
		}
		if j >= len(s) {
			return "", nil, false, 0
		}
		if s[j] == '>' {
			return name, attrs, closing, j + 1
		}
		k := j
		for j < len(s) && s[j] != '=' && s[j] != '>' && s[j] != ' ' && s[j] != '\t' && s[j] != '\n' && s[j] != '\r' && s[j] != '/' {
			j++
		}
		key := strings.ToLower(s[k:j])
		val := ""
		if j < len(s) && s[j] == '=' {
			j++
			if j < len(s) && (s[j] == '"' || s[j] == '\'') {
				q := s[j]
				end := strings.IndexByte(s[j+1:], q)
				if end < 0 {
					return "", nil, false, 0
				}
				val = s[j+1 : j+1+end]
				j += end + 2
			} else {
				k := j
				for j < len(s) && s[j] != '>' && s[j] != ' ' && s[j] != '\t' && s[j] != '\n' {
					j++
				}
				val = s[k:j]
			}
		}
		if key != "" {
			if _, dup := attrs[key]; !dup {
				attrs[key] = html.UnescapeString(val)
			}
		}
	}
	return "", nil, false, 0
}

func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isAlnum(c byte) bool { return isAlpha(c) || (c >= '0' && c <= '9') }

// resolveLink makes href absolute against base; only https links are kept,
// without fragments.
func resolveLink(base *url.URL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") {
		return ""
	}
	r, err := url.Parse(href)
	if err != nil {
		return ""
	}
	u := base.ResolveReference(r)
	if u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	u.Fragment, u.RawFragment = "", ""
	s := u.String()
	if len(s) > maxURLLen {
		return ""
	}
	return s
}

func squeezeBlankLines(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if strings.TrimSpace(l) == "" {
			blank++
			if blank > 1 {
				continue
			}
			l = ""
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// cut caps s at max bytes, on a rune boundary.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	c := max
	for c > 0 && !utf8.RuneStart(s[c]) {
		c--
	}
	return s[:c] + "…"
}
