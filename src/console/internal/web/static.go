package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed static/*
var staticFS embed.FS

// StaticPrefix is where the styles, scripts, brand files and fonts are served
// from.
const StaticPrefix = "/static/"

// NewStaticHandler serves the files under static/: the vendored styles and
// scripts, the brand files and the fonts.
//
// Every file is answered with a strong ETag, the hash of its bytes, and
// Cache-Control: no-cache. A browser then keeps its copy and asks on each page
// whether it is still current: an unchanged file is answered 304 with no body,
// and a new release is never shown stale. Without a validator the browser
// fetched every file again on every page, the fonts among them. The hashes are
// taken once, here, because the files are compiled in and never change while
// the console runs.
//
// Only files are served. A directory, which the file server would list, and a
// name that is not a file are answered 404.
func NewStaticHandler() (http.Handler, error) {
	tags := make(map[string]string)
	err := fs.WalkDir(staticFS, "static", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := staticFS.ReadFile(name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		tags[name] = `"` + hex.EncodeToString(sum[:16]) + `"`
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("web: hashing the static files: %w", err)
	}
	files := http.FileServerFS(staticFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, ok := tags[strings.TrimPrefix(path.Clean(r.URL.Path), "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", tag)
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}), nil
}
