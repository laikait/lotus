package server

import (
	"html"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// The pages a visitor sees when the server itself answers with an error (no site for the address, a missing file, a
// refused request, a backend that is down): a plain, self-contained page with the status code, a title, one sentence
// and a footer. Nothing from the request is echoed in them, and they show no path, version or setting. A site or route
// can still name pages of its own with error_pages; those win. A request that asks only for something other than HTML
// (for example an API client sending Accept: application/json) gets the short plain text it always got.

// errorText is the sentence shown for a status. A status that is not here gets the default.
var errorText = map[int]string{
	http.StatusBadRequest:                  "Your browser sent a request this server could not understand.",
	http.StatusUnauthorized:                "Please sign in to view this page.",
	http.StatusForbidden:                   "You don't have permission to open this page.",
	http.StatusNotFound:                    "We couldn't find the page you were looking for. It may have moved or no longer exist.",
	http.StatusMethodNotAllowed:            "This page doesn't accept that kind of request.",
	http.StatusRequestTimeout:              "The request took too long to arrive. Please try again.",
	http.StatusRequestEntityTooLarge:       "The request is bigger than this server accepts.",
	http.StatusRequestURITooLong:           "The web address is too long.",
	http.StatusMisdirectedRequest:          "This server can't answer for that address.",
	http.StatusTooManyRequests:             "Requests are arriving very quickly. Please wait a moment and try again.",
	http.StatusRequestHeaderFieldsTooLarge: "The request headers are too large.",
	http.StatusInternalServerError:         "Something went wrong on our side. Please try again in a moment.",
	http.StatusNotImplemented:              "This server doesn't support what was asked.",
	http.StatusBadGateway:                  "The server behind this site sent back a bad response. Please try again shortly.",
	http.StatusServiceUnavailable:          "This site is temporarily unavailable. Please try again shortly.",
	http.StatusGatewayTimeout:              "The server behind this site took too long to answer. Please try again shortly.",
}

const errorDefaultText = "The server couldn't complete the request."

// errorTitle is the heading shown under the code.
func errorTitle(code int) string {
	if t := http.StatusText(code); t != "" {
		return t
	}
	return "Error"
}

const errorPageHead = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>%CODE% %TITLE%</title>
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'%3E%3Crect width='64' height='64' rx='15' fill='%236d28d9'/%3E%3Cpath d='M32 50C23 40 23 24 32 9c9 15 9 31 0 41z' fill='%23fff'/%3E%3Cpath d='M32 50c-12-4-17-17-15-30 9 5 15 16 15 30zM32 50c12-4 17-17 15-30-9 5-15 16-15 30z' fill='%23ddd6fe'/%3E%3C/svg%3E">
<style>
*{box-sizing:border-box}
html,body{margin:0;min-height:100%}
body{min-height:100vh;display:flex;flex-direction:column;background:#fff;color:#1f2937;font-family:"Segoe UI",system-ui,-apple-system,"Helvetica Neue",Arial,sans-serif;line-height:1.6}
header{padding:18px 28px;border-bottom:1px solid #e5e7eb;display:flex;align-items:center;gap:10px;font-weight:700;letter-spacing:.14em;font-size:14px;color:#111827}
.logo{width:26px;height:26px;display:block}
main{flex:1;display:flex;align-items:center;justify-content:center;padding:48px 24px}
.box{width:100%;max-width:560px}
.code{margin:0 0 12px;font-size:14px;font-weight:600;letter-spacing:.08em;color:#6d28d9}
.title{margin:0 0 12px;font-size:clamp(28px,5vw,38px);line-height:1.15;font-weight:700;color:#111827}
.text{margin:0;font-size:16px;color:#4b5563}
footer{padding:18px 28px;border-top:1px solid #e5e7eb;font-size:13px;color:#6b7280}
footer b{color:#374151;letter-spacing:.1em}
</style>
</head>
<body>
<header><svg class="logo" viewBox="0 0 64 64" role="img" aria-label="LOTUS"><rect width="64" height="64" rx="15" fill="#6d28d9"/><g transform="translate(0 2)"><path d="M32 50C14 50 8 36 8 30c10 2 18 8 24 20z" fill="#c4b5fd" transform="rotate(-8 32 50)"/><path d="M32 50c18 0 24-14 24-20-10 2-18 8-24 20z" fill="#c4b5fd" transform="rotate(8 32 50)"/><path d="M32 50C20 46 15 33 17 20c9 5 15 16 15 30z" fill="#ddd6fe"/><path d="M32 50c12-4 17-17 15-30-9 5-15 16-15 30z" fill="#ddd6fe"/><path d="M32 50C23 40 23 24 32 9c9 15 9 31 0 41z" fill="#fff"/></g></svg>LOTUS</header>
<main>
<div class="box">
<h1 class="code">%CODE%</h1>
<h2 class="title">%TITLE%</h2>
<p class="text">%TEXT%</p>
</div>
</main>
<footer>Powered by <b>LOTUS</b> web server</footer>
</body>
</html>
`

var (
	errorPagesMu sync.Mutex
	errorPages   = map[int][]byte{}
)

// errorPage returns the HTML page for a status. Each is built once.
func errorPage(code int) []byte {
	errorPagesMu.Lock()
	defer errorPagesMu.Unlock()
	if b, ok := errorPages[code]; ok {
		return b
	}
	text := errorText[code]
	if text == "" {
		text = errorDefaultText
	}
	r := strings.NewReplacer("%CODE%", strconv.Itoa(code), "%TITLE%", html.EscapeString(errorTitle(code)), "%TEXT%", html.EscapeString(text))
	b := []byte(r.Replace(errorPageHead))
	errorPages[code] = b
	return b
}

// wantsHTML says whether the client can be given a page: it sent no Accept header, accepts anything, or names
// text/html. A client that names only other types (application/json, text/plain ...) is sent plain text.
func wantsHTML(r *http.Request) bool {
	accept := r.Header.Get("Accept")
	if accept == "" || strings.Contains(accept, "*/*") {
		return true
	}
	return strings.Contains(strings.ToLower(accept), "text/html")
}

// httpError answers with an error status: the page for a browser, the short plain text for anything else. It is the
// replacement for http.Error on the request path.
func httpError(w http.ResponseWriter, r *http.Request, plain string, code int) {
	if !bodyAllowed(code) || r == nil || !wantsHTML(r) {
		http.Error(w, plain, code)
		return
	}
	body := errorPage(code)
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
