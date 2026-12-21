package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"
)

//go:embed web/*
var assets embed.FS

func dashboard(h *history, paper int, endpoints []string, target string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		data, _ := assets.ReadFile("web/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})
	mux.Handle("GET /web/", http.FileServerFS(assets))
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		jobs := h.list()
		tag := `"empty"`
		if len(jobs) > 0 {
			tag = `"` + jobs[0].ID + `"`
		}
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"paper": paper, "endpoints": endpoints, "jobs": jobs, "testTCP": target != ""})
	})
	mux.HandleFunc("POST /sample", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Thermal") != "sample" {
			http.Error(w, "missing request header", http.StatusForbidden)
			return
		}
		if target != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			if err := send(ctx, "tcp", target, 1, sample()); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		} else {
			h.save("Test", sample())
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /jobs/{id}/{format}", func(w http.ResponseWriter, r *http.Request) {
		id, format := r.PathValue("id"), r.PathValue("format")
		var raw []byte
		if id == "sample" {
			raw = sample()
		} else {
			var err error
			raw, err = h.read(id)
			if err != nil {
				http.NotFound(w, r)
				return
			}
		}
		switch format {
		case "png":
			w.Header().Set("Content-Type", "image/png")
		case "raw":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.bin"`, id))
		case "text", "trace", "hex":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		if format == "hex" && len(raw) > 32768 {
			raw = raw[:32768]
			w.Header().Set("X-Preview-Limit", "32768")
		}
		export(w, raw, paper, format)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err == nil && host != "localhost" && !net.ParseIP(host).IsLoopback() {
			http.Error(w, "local access only", 403)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		mux.ServeHTTP(w, r)
	})
}
