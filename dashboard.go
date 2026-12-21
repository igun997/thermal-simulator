package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"thermal-simulator/internal/bluetooth"
)

//go:embed web/*
var assets embed.FS

// btControls serves the Bluetooth panel. Changing the adapter is a privileged
// act, so every write needs the custom header a cross-site page cannot send.
func btControls(mux *http.ServeMux, bt *bluetooth.Controller) {
	fail := func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusBadGateway) }
	body := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if r.Header.Get("X-Thermal") != "control" {
			http.Error(w, "missing request header", http.StatusForbidden)
			return false
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(v); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /bt", func(w http.ResponseWriter, r *http.Request) {
		st, err := bt.State()
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("POST /bt/adapter", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Discoverable, Pairable, AutoAccept *bool
			Alias                              *string
			Scan                               bool
		}
		if !body(w, r, &in) {
			return
		}
		var errs []error
		if in.Alias != nil {
			errs = append(errs, bt.SetAlias(*in.Alias))
		}
		if in.Pairable != nil {
			errs = append(errs, bt.SetPairable(*in.Pairable))
		}
		if in.Discoverable != nil {
			errs = append(errs, bt.SetDiscoverable(*in.Discoverable))
		}
		if in.AutoAccept != nil {
			errs = append(errs, bt.SetAutoAccept(*in.AutoAccept))
		}
		if in.Scan {
			errs = append(errs, bt.Scan())
		}
		if err := errors.Join(errs...); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /bt/device", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Address, Action string }
		if !body(w, r, &in) {
			return
		}
		if err := bt.DeviceAction(in.Address, in.Action); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func dashboard(h *history, paper int, endpoints []string, target string, bt *bluetooth.Controller) http.Handler {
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
		json.NewEncoder(w).Encode(map[string]any{"paper": paper, "endpoints": endpoints, "jobs": jobs, "testTCP": target != "", "bluetooth": bt != nil})
	})
	if bt != nil {
		btControls(mux, bt)
	}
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
