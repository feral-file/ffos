package workfiles

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/zap"
)

//go:embed page.html
var pageHTML string

var (
	pageTmpl = template.Must(template.New("workfiles").Parse(pageHTML))
	pageCSP  = buildPageCSP(pageHTML)
)

const (
	// fileDownloadWriteDeadline extends the hub's default 30s WriteTimeout for
	// streaming larger saved outputs over local Wi-Fi.
	fileDownloadWriteDeadline = 10 * time.Minute

	notFoundCSP = "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'"
	fileCSP     = "default-src 'none'; sandbox"
)

// buildPageCSP locks the index page's script-src to the exact SHA-256 hash of
// the embedded static <script> block in page.html (formats <time> elements in
// the viewer's local timezone), keeping arbitrary inline scripts forbidden.
func buildPageCSP(doc string) string {
	start := strings.Index(doc, "<script>")
	end := strings.Index(doc, "</script>")
	if start < 0 || end < 0 || end <= start+len("<script>") {
		panic("workfiles: embedded page.html missing inline time formatter script")
	}
	script := doc[start+len("<script>") : end]
	sum := sha256.Sum256([]byte(script))
	hash := base64.StdEncoding.EncodeToString(sum[:])
	return "default-src 'none'; style-src 'unsafe-inline'; script-src 'sha256-" + hash + "'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'"
}

type pageFileView struct {
	Name        string
	EscapedName string
	SizeLabel   string
	TimeISO     string
	TimeLabel   string
	IsImage     bool
}

type pageData struct {
	Title      string
	CountLabel string
	Files      []pageFileView
}

// Handler serves /files/<token>/, /files/<token>/download/<name>, and
// /files/<token>/preview/<name>.
type Handler struct {
	store  *Store
	logger *zap.Logger
}

// NewHandler creates an HTTP handler backed by store.
func NewHandler(store *Store, logger *zap.Logger) *Handler {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &Handler{store: store, logger: logger}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse paths under /files/<token>[/...]. Use RawPath when present so
	// percent-encoded slashes (%2F) are rejected instead of split silently.
	raw := r.URL.EscapedPath()
	rest, ok := strings.CutPrefix(raw, "/files/")
	if !ok || rest == "" {
		writeNotFound(w)
		return
	}

	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		token, err := url.PathUnescape(rest)
		if err != nil {
			writeNotFound(w)
			return
		}
		if _, ok := h.store.Lookup(token); !ok {
			writeNotFound(w)
			return
		}
		http.Redirect(w, r, "/files/"+url.PathEscape(token)+"/", http.StatusFound)
		return
	}

	tokenEscaped := rest[:slash]
	sub := rest[slash+1:]
	token, err := url.PathUnescape(tokenEscaped)
	if err != nil {
		writeNotFound(w)
		return
	}
	sess, ok := h.store.Lookup(token)
	if !ok {
		writeNotFound(w)
		return
	}

	if sub == "" {
		h.serveIndex(w, r, sess)
		return
	}
	if nameEscaped, ok := strings.CutPrefix(sub, "download/"); ok {
		h.serveFile(w, r, sess, nameEscaped, false)
		return
	}
	if nameEscaped, ok := strings.CutPrefix(sub, "preview/"); ok {
		h.serveFile(w, r, sess, nameEscaped, true)
		return
	}
	writeNotFound(w)
}

func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request, sess Session) {
	entries, err := h.store.ListFiles(sess.WorkKey)
	if err != nil {
		h.logger.Error("Failed to list saved work files", zap.Error(err))
		http.Error(w, "Unable to read saved files", http.StatusInternalServerError)
		return
	}

	title := sess.Title
	if title == "" {
		title = "Saved files"
	}
	countLabel := fmt.Sprintf("%d files", len(entries))
	switch len(entries) {
	case 0:
		countLabel = "No files saved yet"
	case 1:
		countLabel = "1 file"
	}

	views := make([]pageFileView, 0, len(entries))
	for _, e := range entries {
		utc := e.ModTime.UTC()
		views = append(views, pageFileView{
			Name:        e.Name,
			EscapedName: url.PathEscape(e.Name),
			SizeLabel:   formatSize(e.Size),
			TimeISO:     utc.Format(time.RFC3339),
			TimeLabel:   utc.Format("Jan 2, 15:04 UTC"),
			IsImage:     e.IsImage,
		})
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", pageCSP)
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err := pageTmpl.Execute(w, pageData{
		Title:      title,
		CountLabel: countLabel,
		Files:      views,
	}); err != nil {
		h.logger.Warn("Failed to render work files page", zap.Error(err))
	}
}

func (h *Handler) serveFile(w http.ResponseWriter, r *http.Request, sess Session, nameEscaped string, preview bool) {
	if nameEscaped == "" || strings.Contains(nameEscaped, "/") {
		writeNotFound(w)
		return
	}
	name, err := url.PathUnescape(nameEscaped)
	if err != nil {
		writeNotFound(w)
		return
	}
	if preview && PreviewContentType(name) == "" {
		writeNotFound(w)
		return
	}

	file, info, err := h.store.OpenFile(sess.WorkKey, name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidFilename) {
			writeNotFound(w)
			return
		}
		h.logger.Error("Failed to open saved work file", zap.Error(err))
		http.Error(w, "Unable to read file", http.StatusInternalServerError)
		return
	}
	defer func() { _ = file.Close() }()

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(fileDownloadWriteDeadline))

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", fileCSP)

	if preview {
		w.Header().Set("Content-Type", PreviewContentType(name))
	} else {
		w.Header().Set("Content-Type", downloadContentType(name))
		w.Header().Set("Content-Disposition", contentDispositionAttachment(name))
	}

	http.ServeContent(w, r, name, info.ModTime(), file)
}

func downloadContentType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".html", ".htm", ".xhtml", ".svg", ".svgz", ".js", ".mjs", ".xml":
		// Force downloads for active document types rather than letting a
		// browser render them inline.
		return "application/octet-stream"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

func contentDispositionAttachment(name string) string {
	var ascii strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 0x20 && c < 0x7f && c != '"' && c != '\\' && c != ';' {
			ascii.WriteByte(c)
		} else {
			ascii.WriteByte('_')
		}
	}
	fallback := ascii.String()
	if fallback == "" {
		fallback = "download"
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, encodeRFC5987(name))
}

// encodeRFC5987 percent-encodes every byte outside RFC 5987 attr-char so
// characters like ';', ',' and '*' cannot terminate or corrupt filename*.
func encodeRFC5987(name string) string {
	const hexDigits = "0123456789ABCDEF"
	var out strings.Builder
	out.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if isRFC5987AttrChar(c) {
			out.WriteByte(c)
		} else {
			out.WriteByte('%')
			out.WriteByte(hexDigits[c>>4])
			out.WriteByte(hexDigits[c&0x0f])
		}
	}
	return out.String()
}

func isRFC5987AttrChar(c byte) bool {
	if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
		return true
	}
	switch c {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func formatSize(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func writeNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", notFoundCSP)
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Link unavailable — FF1</title><style>body{margin:0;padding:48px 20px;background:#0f0f10;color:#f4f4f5;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;text-align:center}p{color:#a1a1aa;max-width:420px;margin:12px auto 0;line-height:1.5}</style></head><body><h1>This link is no longer active</h1><p>Open the QR code on the Art Computer to get a fresh link to the saved files.</p></body></html>`))
}
