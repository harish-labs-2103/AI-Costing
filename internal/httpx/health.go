package httpx

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// Check is a named dependency probe.
type Check struct {
	Name  string
	Probe func(context.Context) error
}

// Live reports that the process is running. It touches no dependency on
// purpose: a liveness probe that fails when the database is down gets the
// process killed and restarted into the same outage, turning a degraded
// service into no service at all.
func Live() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}
}

// Ready reports whether the process can serve traffic, checking dependencies.
// This is the one the load balancer should use.
func Ready(checks ...Check) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		results := make(map[string]string, len(checks))
		healthy := true
		for _, c := range checks {
			if err := c.Probe(ctx); err != nil {
				// The error text stays in the response because /readyz is an
				// operator surface behind the load balancer, not a public one.
				results[c.Name] = err.Error()
				healthy = false
				continue
			}
			results[c.Name] = "ok"
		}

		status := http.StatusOK
		body := map[string]any{"status": "ok", "checks": results}
		if !healthy {
			status = http.StatusServiceUnavailable
			body["status"] = "unavailable"
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
}
