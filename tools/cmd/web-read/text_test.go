// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/url"
	"strings"
	"testing"
)

const samplePage = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>Routing &mdash; Cilium  docs</title>
<style>body{color:red}</style><script>var secret = "drop me";</script></head>
<body>
<nav><a href="/en/stable/">Docs home</a></nav>
<!-- a comment <p>not text</p> -->
<h1>Routing</h1>
<p>Cilium supports <b>native routing</b> and
   encapsulation.<br>Second line &amp; more.</p>
<ul><li>VXLAN</li><li>Geneve</li></ul>
<pre>
cilium config set routing-mode native
  indented line
</pre>
<table><tr><th>Mode</th><th>MTU</th></tr><tr><td>native</td><td>1500</td></tr></table>
<script type="text/javascript">document.write("<p>injected</p>")</script>
<p>See <a href="https://github.com/cilium/cilium/releases">the releases</a>,
<a href="javascript:alert(1)">this</a>, <a href="http://insecure.example.com/">that</a>,
<a href="#top">top</a> and <a href="../#x">network</a>.</p>
<img src="x.png" alt="routing diagram">
<button>Copy</button>
<p>5 &lt; 6 &#x26; tags like <unknown-tag> stay out; a stray < stays</p>
</body></html>`

func TestHTMLToText(t *testing.T) {
	base, _ := url.Parse("https://docs.cilium.io/en/stable/network/routing/")
	title, text, links := htmlToText(samplePage, base)
	if title != "Routing — Cilium docs" {
		t.Errorf("title %q", title)
	}
	for _, want := range []string{
		"# Routing",
		"Cilium supports native routing and encapsulation.\nSecond line & more.",
		"- VXLAN\n- Geneve",
		"```\ncilium config set routing-mode native\n  indented line\n```",
		"| Mode | MTU",
		"[image: routing diagram]",
		"5 < 6 & tags like stay out; a stray < stays",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{"drop me", "color:red", "not text", "injected", "Copy", "charset"} {
		if strings.Contains(text, gone) {
			t.Errorf("text keeps %q:\n%s", gone, text)
		}
	}
	got := map[string]string{}
	for _, l := range links {
		got[l.URL] = l.Text
	}
	want := map[string]string{
		"https://docs.cilium.io/en/stable/":         "Docs home",
		"https://github.com/cilium/cilium/releases": "the releases",
		"https://docs.cilium.io/en/stable/network/": "network",
	}
	if len(got) != len(want) {
		t.Errorf("links %v", links)
	}
	for u, txt := range want {
		if got[u] != txt {
			t.Errorf("link %s: %q (all: %v)", u, got[u], links)
		}
	}
}

func TestHTMLToTextSurvivesJunk(t *testing.T) {
	base, _ := url.Parse("https://example.com/")
	for _, src := range []string{"", "<", "<<<>>>", "<a href='unterminated", "<!-- never closed", "<script>no end",
		"<p", "</>", "<![CDATA[x", strings.Repeat("<div>", 10000), "<a href=x>" + strings.Repeat("y", 1<<16)} {
		_, _, _ = htmlToText(src, base) // no panic, no hang
	}
}
