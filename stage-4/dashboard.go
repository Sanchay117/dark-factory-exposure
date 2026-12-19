package main

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"strings"
)

//go:embed web/dashboard.html web/dashboard.css web/dashboard.js
var webFS embed.FS

// dashboardPage assembles the single self-contained page (inline CSS and JS, nothing loaded from
// any other host) and the Content-Security-Policy that allows exactly that CSS and JS.
func dashboardPage() (page []byte, csp string) {
	read := func(name string) string {
		b, err := webFS.ReadFile("web/" + name)
		if err != nil {
			panic(err)
		}
		return string(b)
	}
	css, js := "\n"+strings.TrimSpace(read("dashboard.css"))+"\n", "\n"+strings.TrimSpace(read("dashboard.js"))+"\n"
	html := read("dashboard.html")
	html = strings.Replace(html, "\n{{CSS}}\n", css, 1)
	html = strings.Replace(html, "\n{{JS}}\n", js, 1)
	hash := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	csp = "default-src 'none'; script-src " + hash(js) + "; style-src " + hash(css) +
		"; connect-src 'self'; img-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	return []byte(html), csp
}
