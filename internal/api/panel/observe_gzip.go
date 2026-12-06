package panel

import (
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"

	openapi "openagentx/internal/api"
)

// SSE must receive the original writer: no compressor, buffering, or altered
// Flusher behavior. Only Observe JSON bodies negotiate compression.
func serveObserveJSON(next http.Handler, w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/api/observe/v1/") || r.URL.Path == openapi.ObserveEventsStreamPath {
		next.ServeHTTP(w, r)
		return
	}
	addAcceptEncodingVary(w.Header())
	if !acceptsGzip(r.Header.Values("Accept-Encoding")) {
		next.ServeHTTP(w, r)
		return
	}
	writer := &observeGzipWriter{ResponseWriter: w}
	defer func() {
		if writer.compressor != nil {
			_ = writer.compressor.Close()
		}
	}()
	next.ServeHTTP(writer, r)
}

func addAcceptEncodingVary(header http.Header) {
	for _, value := range header.Values("Vary") {
		for _, token := range strings.Split(value, ",") {
			if token = strings.TrimSpace(token); token == "*" || strings.EqualFold(token, "Accept-Encoding") {
				return
			}
		}
	}
	header.Add("Vary", "Accept-Encoding")
}

func acceptsGzip(values []string) bool {
	explicit, wildcard := -1.0, -1.0
	for _, value := range values {
		for _, entry := range strings.Split(value, ",") {
			parts := strings.Split(entry, ";")
			coding := strings.TrimSpace(parts[0])
			if !strings.EqualFold(coding, "gzip") && coding != "*" {
				continue
			}
			quality := 1.0
			if len(parts) > 1 {
				quality = 0 // Malformed weights never enable compression.
				name, raw, ok := strings.Cut(strings.TrimSpace(parts[1]), "=")
				raw = strings.TrimSpace(raw)
				if len(parts) == 2 && ok && strings.EqualFold(strings.TrimSpace(name), "q") && validEncodingQuality(raw) {
					quality, _ = strconv.ParseFloat(raw, 64)
				}
			}
			target := &wildcard
			if strings.EqualFold(coding, "gzip") {
				target = &explicit
			}
			// Conflicting duplicates are treated conservatively: q=0 always wins.
			if *target < 0 || quality < *target {
				*target = quality
			}
		}
	}
	if explicit >= 0 {
		return explicit > 0
	}
	return wildcard > 0
}

func validEncodingQuality(raw string) bool {
	if raw == "0" || raw == "1" {
		return true
	}
	if len(raw) < 2 || len(raw) > 5 || (raw[0] != '0' && raw[0] != '1') || raw[1] != '.' {
		return false
	}
	for _, digit := range raw[2:] {
		if digit < '0' || digit > '9' || raw[0] == '1' && digit != '0' {
			return false
		}
	}
	return true
}

type observeGzipWriter struct {
	http.ResponseWriter
	compressor  *gzip.Writer
	wroteHeader bool
}

func (w *observeGzipWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	contentType := strings.TrimSpace(strings.Split(w.Header().Get("Content-Type"), ";")[0])
	if strings.EqualFold(contentType, "application/json") && w.Header().Get("Content-Encoding") == "" && status != http.StatusNoContent && status != http.StatusNotModified {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		w.compressor = gzip.NewWriter(w.ResponseWriter)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *observeGzipWriter) Write(body []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.compressor != nil {
		return w.compressor.Write(body)
	}
	return w.ResponseWriter.Write(body)
}

func (w *observeGzipWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
