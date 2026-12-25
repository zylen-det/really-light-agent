//go:build webui

package main

import (
	"embed"
	"io/fs"
	"net/http"

	"really-light-agent/internal/acp"
)

//go:embed all:webui_dist
var webuiDist embed.FS

func init() {
	sub, err := fs.Sub(webuiDist, "webui_dist")
	if err == nil {
		acp.DefaultWebUI = http.FileServer(http.FS(sub))
	}
}
