package fileserver

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type Handler struct {
	Root string
}

func (h *Handler) ServeAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/assets/")
	if name == "" {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(h.Root, name)
	data, err := os.ReadFile(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(data)
}
