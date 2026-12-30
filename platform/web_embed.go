//go:build webui

package main

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed ui
var webFiles embed.FS

func webHandler() http.Handler {
	sub, _ := fs.Sub(webFiles, "ui")
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clone := r.Clone(r.Context())
		u := *r.URL
		if _, err := fs.Stat(sub, strings.TrimPrefix(u.Path, "/")); err != nil {
			u.Path = "/"
		}
		clone.URL = &u
		files.ServeHTTP(w, clone)
	})
}
