package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"

	"windowop/bench"
)

//go:embed web/*
var webFS embed.FS

func main() {
	addr := flag.String("addr", ":8080", "监听地址")
	reportPath := flag.String("report", "bench-report.json", "基准报告 JSON 路径")
	flag.Parse()

	mux := http.NewServeMux()

	// 动画轨迹 API。
	mux.HandleFunc("/api/trace", func(w http.ResponseWriter, r *http.Request) {
		var spec bench.TraceSpec
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		} else {
			// GET 用默认规格，方便直接点开看。
			spec = defaultTrace()
		}
		steps, order, frame, err := bench.BuildTrace(spec)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{
			"steps": steps, "order": order.Dir.String() + " " + order.Nulls.String(),
			"frame": frame.String(), "n": len(steps),
		})
	})

	// 基准报告 API。
	mux.HandleFunc("/api/report", func(w http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(*reportPath)
		if err != nil {
			// 报告不存在时现场跑一份（可能耗时）。
			if err := bench.FullReport(*reportPath); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			data, _ = os.ReadFile(*reportPath)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	})

	// 静态页面。
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("/", http.FileServer(http.FS(sub)))

	fmt.Printf("窗口算子可视化：http://localhost%s\n", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

func defaultTrace() bench.TraceSpec {
	return bench.TraceSpec{
		FrameType: "rows", StartKind: "preceding", EndKind: "following",
		Offset: 3, Direction: "asc", Nulls: "last", Rows: 32,
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}
