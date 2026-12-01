// Package staticfiles serves files from a document root. Every file lookup
// goes through fspath, so traversal, symlink and hidden-file rules are
// enforced there and not here.
//
// Conditional requests (ETag, Last-Modified), Range requests and HEAD are
// handled by net/http's ServeContent. Files are streamed from disk; because
// the response writer is not wrapped in a way that hides io.ReaderFrom, Go can
// use sendfile (Linux, FreeBSD) or TransmitFile (Windows).
package staticfiles

import (
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/laikait/lotus/internal/compress"
	"github.com/laikait/lotus/internal/fspath"
)

// Handler serves one document root.
type Handler struct {
	res    *fspath.Resolver
	index  []string
	log    *slog.Logger
	mimeBy map[string]string
	pre    []string // codings of the precompressed copies served, in the server's order
	errFn  func(w http.ResponseWriter, r *http.Request, message string, status int)
}

// Options configure a Handler.
type Options struct {
	// Index lists the files tried, in order, for a request that names a directory.
	Index []string
	// Logger receives unexpected errors (not 404s). Nil discards them.
	Logger *slog.Logger
	// MIME overrides or adds content types by extension, e.g. ".wasm": "application/wasm".
	MIME map[string]string
	// Precompressed lists the codings ("br", "zstd", "gzip") for which a file's
	// copy (file.css.br, .zst, .gz) is served in place of the file when the
	// client accepts that coding, in the server's order of preference.
	Precompressed []string
	// ErrorFn writes an error response (the status and a short plain message). Nil: http.Error. The server gives its
	// own pages here.
	ErrorFn func(w http.ResponseWriter, r *http.Request, message string, status int)
}

// extensions of precompressed copies.
var copyExt = map[string]string{compress.Brotli: ".br", compress.Zstd: ".zst", compress.Gzip: ".gz"}

// New creates a handler that serves files from res.
func New(res *fspath.Resolver, opts Options) *Handler {
	h := &Handler{res: res, index: opts.Index, log: opts.Logger, mimeBy: map[string]string{}, errFn: opts.ErrorFn}
	if len(h.index) == 0 {
		h.index = []string{"index.html"}
	}
	for ext, typ := range opts.MIME {
		h.mimeBy[strings.ToLower(ext)] = typ
	}
	for _, c := range opts.Precompressed {
		if _, ok := copyExt[c]; ok {
			h.pre = append(h.pre, c)
		}
	}
	return h
}

// Outcome describes what the handler would do for a request, without doing it.
// ServeHTTP and Describe share one decision (resolve), so they can't disagree.
type Outcome struct {
	Status   int    // 200 for a file, else the error or redirect status
	File     string // the file served, as a URL path (Status 200)
	Redirect string // the Location of a redirect (Status 301)
	Message  string // why, for an error
}

// plan is the decision for one request. A non-nil file must be closed by the caller.
type plan struct {
	Outcome
	file *fspath.File
	err  error // an unexpected error, to be logged
}

// resolve decides what a request for urlPath gets: a file to serve, a
// redirect, or an error status. rawQuery is only carried into redirects.
//
// refuse, when not nil, is asked about every file that would be served (given
// as a path below the root); a true answer makes the request a 403. It is how
// PHP source is kept from being served as text.
func (h *Handler) resolve(urlPath, rawQuery string, refuse func(rel string) bool) plan {
	f, err := h.res.Open(urlPath)
	if err != nil {
		return h.failure(err)
	}
	if !f.Info.IsDir() {
		if refuse != nil && refuse(f.Rel) {
			f.Close()
			return plan{Outcome: Outcome{Status: http.StatusForbidden, Message: "forbidden"}}
		}
		return plan{Outcome: Outcome{Status: http.StatusOK, File: "/" + f.Rel}, file: f}
	}
	defer f.Close()

	// A directory: redirect to the canonical URL, then serve its index file.
	// Directory listings are not supported.
	if !strings.HasSuffix(urlPath, "/") {
		u := url.URL{Path: path.Base(urlPath) + "/", RawQuery: rawQuery}
		return plan{Outcome: Outcome{Status: http.StatusMovedPermanently, Redirect: u.String()}}
	}
	base := "/"
	if f.Rel != "" && f.Rel != "." {
		base = "/" + f.Rel + "/"
	}
	for _, name := range h.index {
		idx, err := h.res.Open(base + name)
		if err != nil {
			if errors.Is(err, fspath.ErrNotFound) || errors.Is(err, fspath.ErrForbidden) {
				continue
			}
			return h.failure(err)
		}
		if idx.Info.IsDir() {
			idx.Close()
			continue
		}
		return plan{Outcome: Outcome{Status: http.StatusOK, File: "/" + idx.Rel}, file: idx}
	}
	return plan{Outcome: Outcome{Status: http.StatusForbidden, Message: "forbidden"}}
}

// failure maps resolver errors to HTTP statuses. Messages never reveal file
// system paths.
func (h *Handler) failure(err error) plan {
	switch {
	case errors.Is(err, fspath.ErrNotFound):
		return plan{Outcome: Outcome{Status: http.StatusNotFound, Message: "404 page not found"}}
	case errors.Is(err, fspath.ErrForbidden):
		return plan{Outcome: Outcome{Status: http.StatusForbidden, Message: "forbidden"}}
	case errors.Is(err, fspath.ErrBadPath):
		return plan{Outcome: Outcome{Status: http.StatusBadRequest, Message: "bad request"}}
	}
	return plan{Outcome: Outcome{Status: http.StatusInternalServerError, Message: "internal server error"}, err: err}
}

// Describe reports what ServeHTTP would do for method and urlPath, without
// writing a response.
func (h *Handler) Describe(method, urlPath string) Outcome {
	return h.DescribeWith(method, urlPath, nil)
}

// DescribeWith is Describe for requests served with ServeWith(refuse).
func (h *Handler) DescribeWith(method, urlPath string, refuse func(rel string) bool) Outcome {
	if method != http.MethodGet && method != http.MethodHead {
		return Outcome{Status: http.StatusMethodNotAllowed, Message: "method not allowed"}
	}
	return h.Locate(urlPath, refuse)
}

// Locate reports which file urlPath leads to (following directory redirects
// and index files), whatever the request method.
func (h *Handler) Locate(urlPath string, refuse func(rel string) bool) Outcome {
	p := h.resolve(urlPath, "", refuse)
	if p.file != nil {
		p.file.Close()
	}
	if p.Redirect != "" { // ServeHTTP lets http.Redirect resolve the relative form
		p.Redirect = urlPath + "/"
	}
	return p.Outcome
}

// Root returns the document root directory.
func (h *Handler) Root() string { return h.res.Root() }

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.ServeWith(w, r, nil)
}

// ServeWith is ServeHTTP with a refuse hook (see resolve).
func (h *Handler) ServeWith(w http.ResponseWriter, r *http.Request, refuse func(rel string) bool) {
	var p plan
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		p = plan{Outcome: Outcome{Status: http.StatusMethodNotAllowed, Message: "method not allowed"}}
	} else {
		p = h.resolve(r.URL.Path, r.URL.RawQuery, refuse)
	}
	switch {
	case p.file != nil:
		defer p.file.Close()
		h.serveFile(w, r, p.file)
	case p.Redirect != "":
		http.Redirect(w, r, p.Redirect, p.Status)
	default:
		if p.Status == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", "GET, HEAD")
		}
		if p.err != nil && h.log != nil {
			h.log.Error("static file error", "path", r.URL.Path, "error", p.err)
		}
		if h.errFn != nil {
			h.errFn(w, r, p.Message, p.Status)
			return
		}
		http.Error(w, p.Message, p.Status)
	}
}

// Stat reports whether urlPath names an existing file or directory that the
// resolver would let ServeHTTP open. Paths the policy forbids (hidden files,
// escaping symlinks) and unexpected errors count as "not found", so a
// try_files list falls through to its next candidate instead of revealing that
// a forbidden file exists.
func (h *Handler) Stat(urlPath string) (isDir, exists bool) {
	f, err := h.res.Open(urlPath)
	if err != nil {
		return false, false
	}
	defer f.Close()
	return f.Info.IsDir(), true
}

func (h *Handler) serveFile(w http.ResponseWriter, r *http.Request, f *fspath.File) {
	hdr := w.Header()
	if hdr.Get("Content-Type") == "" {
		if typ := h.contentType(f.Rel); typ != "" {
			hdr.Set("Content-Type", typ)
		}
	}
	body := f // what is sent: the file, or a precompressed copy of it
	if len(h.pre) > 0 {
		// The answer now depends on what the client accepts.
		if !varies(hdr, "Accept-Encoding") {
			hdr.Add("Vary", "Accept-Encoding")
		}
		if coding, c := h.copyFor(r, f); c != nil {
			defer c.Close()
			hdr.Set("Content-Encoding", coding)
			body = c
		}
	}
	if hdr.Get("Etag") == "" {
		hdr.Set("Etag", etag(body)) // a copy has its own, as its bytes differ
	}
	http.ServeContent(w, r, f.Info.Name(), f.Info.ModTime(), body.File)
}

// copyFor opens the precompressed copy of f that the client accepts best, if
// there is one that is not older than f. The copy is opened through the same
// resolver as every file, so the symlink and dotfile rules apply to it.
func (h *Handler) copyFor(r *http.Request, f *fspath.File) (string, *fspath.File) {
	for _, coding := range compress.Negotiate(r.Header.Get("Accept-Encoding"), h.pre) {
		c, err := h.res.Open("/" + f.Rel + copyExt[coding])
		if err != nil {
			continue
		}
		if c.Info.IsDir() || c.Info.Size() == 0 || c.Info.ModTime().Before(f.Info.ModTime()) {
			c.Close()
			continue
		}
		return coding, c
	}
	return "", nil
}

func varies(h http.Header, name string) bool {
	for _, line := range h.Values("Vary") {
		for _, v := range strings.Split(line, ",") {
			if v = strings.TrimSpace(v); v == "*" || strings.EqualFold(v, name) {
				return true
			}
		}
	}
	return false
}

// etag is a weak validator built from size and modification time.
func etag(f *fspath.File) string {
	return fmt.Sprintf(`W/"%s-%s"`,
		strconv.FormatInt(f.Info.Size(), 16), strconv.FormatInt(f.Info.ModTime().UnixNano(), 16))
}

func (h *Handler) contentType(rel string) string {
	ext := strings.ToLower(path.Ext(rel))
	if ext == "" {
		return ""
	}
	if t, ok := h.mimeBy[ext]; ok {
		return t
	}
	return mime.TypeByExtension(ext) // empty if unknown: ServeContent then sniffs
}
