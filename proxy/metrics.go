package proxy

import (
	"fmt"
	"net/http"
	"sync/atomic"
)

// SetLogURLs controls opt-in sensitive request logging; set before serving.
func (p *Proxy) SetLogURLs(enabled bool) { p.logURLs = enabled }

// MetricsHandler is intended for a separate, private monitoring listener.
func (p *Proxy) MetricsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		read, written := atomic.LoadUint64(&p.ReadCount), atomic.LoadUint64(&p.WriteCount)
		metrics := []struct{name, help string; value uint64}{
			{"compy_response_input_bytes_total", "Response body bytes read before transformation (not wire bytes).", read},
			{"compy_response_output_bytes_total", "Response body bytes written after transformation; excludes tunnels.", written},
			{"compy_requests_total", "HTTP requests including CONNECT and intercepted requests.", atomic.LoadUint64(&p.requests)},
			{"compy_request_errors_total", "Errors returned by proxy handlers.", atomic.LoadUint64(&p.requestErrors)},
			{"compy_mitm_connections_total", "Attempted intercepted CONNECT sessions.", atomic.LoadUint64(&p.mitmConnections)},
			{"compy_tunnel_connections_total", "Accepted passthrough CONNECT sessions.", atomic.LoadUint64(&p.tunnelConnections)},
			{"compy_fallback_events_total", "Upstream probe fallback or client certificate rejection cached.", atomic.LoadUint64(&p.fallbackEvents)},
		}
		for _, m := range metrics {
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", m.name,m.help,m.name,m.name,m.value)
		}
		fmt.Fprintf(w, "# HELP compy_response_net_bytes_saved Net body bytes avoided; may be negative.\n# TYPE compy_response_net_bytes_saved gauge\ncompy_response_net_bytes_saved %.0f\n", float64(read)-float64(written))
	})
	return mux
}
