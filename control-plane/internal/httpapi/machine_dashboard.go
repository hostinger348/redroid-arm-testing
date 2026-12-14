package httpapi

import (
	_ "embed"
	"net/http"
)

//go:embed machine_dashboard.html
var machineDashboardHTML []byte

//go:embed machine_dashboard.js
var machineDashboardJS []byte

func machineDashboard(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	_, _ = w.Write(machineDashboardHTML)
}

func machineDashboardScript(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write(machineDashboardJS)
}
