//go:build !webui

package main

import "net/http"

func webHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Platform API is running. Build with make build-platform-web to include the web UI.", http.StatusNotFound)
	})
}
