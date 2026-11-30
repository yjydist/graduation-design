package httpx

import "net/http"

// JSONRoutes adds request correlation, security headers and JSON route errors
// while retaining ServeMux dispatch and its Allow header for method failures.
func JSONRoutes(mux *http.ServeMux) http.Handler {
	return WithRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		fallback, pattern := mux.Handler(r)
		if pattern == "" {
			fallback.ServeHTTP(&routeErrorWriter{ResponseWriter: w, requestID: RequestID(r)}, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

// routeErrorWriter replaces only the standard router's error body. Matched
// handlers receive the original writer with its optional interfaces intact.
type routeErrorWriter struct {
	http.ResponseWriter
	requestID    string
	replacedBody bool
}

func (w *routeErrorWriter) WriteHeader(status int) {
	var code string
	switch status {
	case http.StatusNotFound:
		code = "NOT_FOUND"
	case http.StatusMethodNotAllowed:
		code = "METHOD_NOT_ALLOWED"
	default:
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.replacedBody = true
	WriteError(w.ResponseWriter, status, w.requestID, code, nil, http.StatusText(status))
}

func (w *routeErrorWriter) Write(body []byte) (int, error) {
	if w.replacedBody {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}
