// This file is part of Elpan software.
//
// (c) PT Elpan Solusi Digital <https://elpan.io>
//
// For the full copyright and license information, please view the LICENSE file
// that was distributed with this source code.

package satellite

import (
	"encoding/json"
	"net/http"
)

// HealthHandler answers /healthz: 200 with the status while the daemon
// makes progress, 503 when it is overdue (stuck).
func (a *Agent) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		st := a.Status()
		a.mu.Lock()
		due := a.healthDue
		a.mu.Unlock()
		code := http.StatusOK
		if !due.IsZero() && a.o.Now().After(due) {
			code = http.StatusServiceUnavailable
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(st)
	})
	return mux
}
