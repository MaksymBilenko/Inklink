package main

import (
	"embed"
	"encoding/json"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

//go:embed web/*
var assets embed.FS

func (b *bridge) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /ipp/{id}", b.print)
	mux.HandleFunc("POST /ipp/{id}/job/{resource...}", b.print)
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		recent := b.recent
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"interface": b.iface.Name, "address": b.address(), "auto": b.auto, "persistent": b.stateFile != "", "mdns": !b.lan.Addr().IsLoopback(), "printers": b.snapshot(), "recent": recent})
	})
	mux.HandleFunc("POST /api/printers", func(w http.ResponseWriter, r *http.Request) {
		var cmd struct{ Action, ID, URI string }
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&cmd) != nil {
			http.Error(w, "expected a JSON command", 400)
			return
		}
		if err := b.change(cmd.Action, cmd.ID, cmd.URI); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, file := range []string{"index.html", "style.css", "app.js", "printer.svg"} {
		path := "/" + file
		if file == "index.html" {
			path = "/{$}"
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, assets, "web/"+file) })
	}
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !b.local(peer.Addr().Unmap()) {
			http.Error(w, "LAN access only", 403)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/ipp/") {
			if b.admin.IsValid() && peer.Addr().Unmap() != b.admin {
				http.Error(w, "dashboard access restricted", 403)
				return
			}
			if r.Host != b.address() && r.Host != b.hostname()+":"+strconv.Itoa(b.port) && !(b.port == 80 && (r.Host == b.hostname() || r.Host == b.lan.Addr().String())) {
				http.Error(w, "open the dashboard at http://"+b.address(), 403)
				return
			}
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		protected.ServeHTTP(w, r)
	})
}
