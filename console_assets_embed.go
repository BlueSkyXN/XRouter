//go:build webui

package main

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed web/console/dist
var consoleFiles embed.FS

func consoleAssets() http.Handler {
	sub, _ := fs.Sub(consoleFiles, "web/console/dist")
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clone := r.Clone(r.Context())
		u := *r.URL
		u.Path = strings.TrimPrefix(u.Path, "/console")
		if _, err := fs.Stat(sub, strings.TrimPrefix(u.Path, "/")); err != nil {
			u.Path = "/"
		}
		clone.URL = &u
		files.ServeHTTP(w, clone)
	})
}
