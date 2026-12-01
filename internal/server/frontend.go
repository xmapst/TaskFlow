package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// frontendFS holds the web UI as built by `npm run build`: every file is stored
// gzip-compressed with a ".gz" suffix (see webui/vite.config.ts).
//
//go:embed static/index.html.gz static/assets
var frontendFS embed.FS

// frontend serves the embedded web UI. The files stay compressed in memory: a
// client that accepts gzip gets them as they are, any other client gets them
// decompressed per request.
type frontend struct {
	files map[string]*frontendFile
}

type frontendFile struct {
	gz           []byte
	contentType  string
	etag         string
	cacheControl string
}

// newFrontend indexes the embedded files by their uncompressed path, such as
// "index.html" or "assets/index-abc.js".
func newFrontend() (*frontend, error) {
	root, err := fs.Sub(frontendFS, "static")
	if err != nil {
		return nil, err
	}
	f := &frontend{files: make(map[string]*frontendFile)}
	err = fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		plain, ok := strings.CutSuffix(name, ".gz")
		if !ok {
			return fmt.Errorf("frontend file %s is not gzip-compressed", name)
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		contentType := mime.TypeByExtension(path.Ext(plain))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		f.files[plain] = &frontendFile{
			gz:           data,
			contentType:  contentType,
			etag:         hex.EncodeToString(sum[:8]),
			cacheControl: frontendCacheControl(plain),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return f, nil
}

// frontendCacheControl: the bundler puts a content hash in every file name
// under assets/, so those never change. The service worker script and
// index.html keep their names and must be revalidated.
func frontendCacheControl(name string) string {
	if strings.HasPrefix(name, "assets/") && !strings.HasPrefix(name, "assets/terminal-download/") {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache"
}

// ServeHTTP serves GET and HEAD requests for the web UI.
func (f *frontend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	file, ok := f.files[name]
	if !ok {
		http.NotFound(w, r)
		return
	}

	h := w.Header()
	h.Set("Content-Type", file.contentType)
	h.Set("Cache-Control", file.cacheControl)
	h.Add("Vary", "Accept-Encoding")

	if acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		h.Set("ETag", `"`+file.etag+`-gz"`)
		// A byte range of the compressed form is meaningless to the client.
		r.Header.Del("Range")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(file.gz))
		return
	}

	zr, err := gzip.NewReader(bytes.NewReader(file.gz))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.Set("ETag", `"`+file.etag+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(raw))
}

// acceptsGzip reports whether the request's Accept-Encoding allows gzip.
func acceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		coding, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			continue
		}
		q, ok := strings.CutPrefix(strings.TrimSpace(params), "q=")
		if !ok {
			return true
		}
		weight, err := strconv.ParseFloat(q, 64)
		return err != nil || weight > 0
	}
	return false
}
