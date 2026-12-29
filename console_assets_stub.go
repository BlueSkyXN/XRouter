//go:build !webui

package main

import "net/http"

func consoleAssets() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Console assets are not bundled. Use make build-console.", 404)
	})
}
