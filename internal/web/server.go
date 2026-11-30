// Package web 提供内嵌的可视化页面与数据 HTTP 服务。
package web

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

//go:embed static/*
var staticFS embed.FS

// Register 把页面与数据接口挂到 mux 上。
//   - /            内嵌单页应用
//   - /api/<name>  读取 dataDir 下的 <name>.json
func Register(mux *http.ServeMux, dataDir string) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))
	mux.Handle("/", fileServer)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/api/")
		name = strings.TrimSuffix(name, ".json")
		// 防路径穿越
		if strings.ContainsAny(name, `/\`) || name == "" || name == "." || name == ".." {
			http.Error(w, "bad dataset name", http.StatusBadRequest)
			return
		}
		path := filepath.Join(dataDir, name+".json")
		b, err := os.ReadFile(path)
		if err != nil {
			http.Error(w, "数据集不存在: "+name+".json（先运行 windowbench all）", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	})
}
