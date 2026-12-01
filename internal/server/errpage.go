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
	http.StatusBadRequest:                  "The request could not be understood by the server.",
	http.StatusUnauthorized:                "This resource requires authentication.",
	http.StatusForbidden:                   "You do not have permission to access this resource.",
	http.StatusNotFound:                    "The resource requested could not be found on this server!",
	http.StatusMethodNotAllowed:            "The method used is not allowed for this resource.",
	http.StatusRequestTimeout:              "The server timed out waiting for the request.",
	http.StatusRequestEntityTooLarge:       "The request is larger than the server allows.",
	http.StatusRequestURITooLong:           "The address requested is too long.",
	http.StatusMisdirectedRequest:          "This server cannot answer for the address requested.",
	http.StatusTooManyRequests:             "Too many requests were made in a short time. Please try again shortly.",
	http.StatusRequestHeaderFieldsTooLarge: "The request headers are too large.",
	http.StatusInternalServerError:         "The server encountered an internal error and could not complete your request.",
	http.StatusNotImplemented:              "The server does not support the request made.",
	http.StatusBadGateway:                  "The server received an invalid response from an upstream server.",
	http.StatusServiceUnavailable:          "The server is temporarily unable to service your request. Please try again later.",
	http.StatusGatewayTimeout:              "The upstream server did not respond in time.",
}

const errorDefaultText = "The server could not complete your request."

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
html,body{height:100%;margin:0}
body{display:flex;flex-direction:column;min-height:100vh;background:#fff;color:#444;font-family:"Helvetica Neue",Helvetica,Arial,"Segoe UI",sans-serif}
main{flex:1;display:flex;flex-direction:column;align-items:center;justify-content:center;padding:32px 20px 48px;text-align:center}
.code{margin:0;font-size:clamp(84px,17vw,150px);line-height:1;font-weight:800;color:#444;letter-spacing:-.02em}
.title{margin:8px 0 14px;font-size:clamp(24px,4vw,32px);font-weight:700;color:#444}
.text{margin:0;max-width:34em;font-size:14px;line-height:1.6;color:#555}
footer{background:#444;color:#fff;padding:16px 18px 18px;font-size:12px;line-height:1.7}
footer b{font-weight:700;letter-spacing:.08em}
</style>
</head>
<body>
<main>
<h1 class="code">%CODE%</h1>
<h2 class="title">%TITLE%</h2>
<p class="text">%TEXT%</p>
</main>
<footer>Proudly powered by <b>LOTUS</b> web server</footer>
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
