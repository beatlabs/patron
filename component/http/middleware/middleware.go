package middleware

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"

	"github.com/beatlabs/patron/component/http/auth"
	"github.com/beatlabs/patron/component/http/cache"
	"github.com/beatlabs/patron/correlation"
	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/observability/log"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/time/rate"
)

const (
	gzipHeader              = "gzip"
	deflateHeader           = "deflate"
	identityHeader          = "identity"
	anythingHeader          = "*"
	appVersionHeader        = "X-App-Version"
	appNameHeader           = "X-App-Name"
	varyHeader              = "Vary"
	maxResponsePayloadBytes = 64 * 1024 // 64 KB cap for error payload logging
	minCompressionLevel     = -2        // zlib.HuffmanOnly
	maxCompressionLevel     = 9         // zlib.BestCompression
	compressionLevels       = maxCompressionLevel - minCompressionLevel + 1
)

var (
	gzipWriterPools  [compressionLevels]sync.Pool
	flateWriterPools [compressionLevels]sync.Pool
)

func compressionPoolIndex(level int) (int, bool) {
	if level < minCompressionLevel || level > maxCompressionLevel {
		return 0, false
	}
	return level - minCompressionLevel, true
}

func getGzipWriter(w io.Writer, level int) (*gzip.Writer, error) {
	idx, ok := compressionPoolIndex(level)
	if !ok {
		return gzip.NewWriterLevel(w, level)
	}
	if gz, ok := gzipWriterPools[idx].Get().(*gzip.Writer); ok && gz != nil {
		gz.Reset(w)
		return gz, nil
	}
	return gzip.NewWriterLevel(w, level)
}

func putGzipWriter(gz *gzip.Writer, level int) {
	idx, ok := compressionPoolIndex(level)
	if !ok {
		return
	}
	gz.Reset(io.Discard)
	gzipWriterPools[idx].Put(gz)
}

func getFlateWriter(w io.Writer, level int) (*zlib.Writer, error) {
	idx, ok := compressionPoolIndex(level)
	if !ok {
		return zlib.NewWriterLevel(w, level)
	}
	if fl, ok := flateWriterPools[idx].Get().(*zlib.Writer); ok && fl != nil {
		fl.Reset(w)
		return fl, nil
	}
	return zlib.NewWriterLevel(w, level)
}

func putFlateWriter(fl *zlib.Writer, level int) {
	idx, ok := compressionPoolIndex(level)
	if !ok {
		return
	}
	fl.Reset(io.Discard)
	flateWriterPools[idx].Put(fl)
}

type responseWriter struct {
	status              int
	statusHeaderWritten bool
	capturePayload      bool
	shouldCapture       func(int) bool
	responsePayload     bytes.Buffer
	writer              http.ResponseWriter
}

func newResponseWriter(w http.ResponseWriter, capturePayload bool, shouldCapture func(int) bool) *responseWriter {
	return &responseWriter{
		status:         -1,
		writer:         w,
		capturePayload: capturePayload,
		shouldCapture:  shouldCapture,
	}
}

// Status returns the http response status.
func (w *responseWriter) Status() int {
	return w.status
}

// Header returns the Header.
func (w *responseWriter) Header() http.Header {
	return w.writer.Header()
}

// Write to the internal responseWriter and sets the status if not set already.
func (w *responseWriter) Write(d []byte) (int, error) {
	if !w.statusHeaderWritten {
		w.status = http.StatusOK
		w.statusHeaderWritten = true
	}

	value, err := w.writer.Write(d)
	if err != nil {
		return value, err
	}

	if w.capturePayload && (w.shouldCapture == nil || w.shouldCapture(w.status)) {
		w.writePayload(d[:value])
	}

	return value, err
}

func (w *responseWriter) writePayload(d []byte) {
	remaining := maxResponsePayloadBytes - w.responsePayload.Len()
	if remaining <= 0 {
		return
	}
	if len(d) > remaining {
		d = d[:remaining]
	}
	w.responsePayload.Write(d)
}

// WriteHeader writes the internal Header and saves the status for retrieval.
func (w *responseWriter) WriteHeader(code int) {
	w.status = code
	w.writer.WriteHeader(code)
	w.statusHeaderWritten = true
}

// Func type declaration of middleware func.
type Func func(next http.Handler) http.Handler

// NewRecovery creates a Func that ensures recovery and no panic.
func NewRecovery() Func {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if r := recover(); r != nil {
					var err error
					switch x := r.(type) {
					case string:
						err = errors.New(x)
					case error:
						err = x
					default:
						err = errors.New("unknown panic")
					}
					slog.Error("recovering from a failure", log.ErrorAttr(err), slog.String("stack", string(debug.Stack())))
					http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// NewAppNameVersion adds an app method header and an app path header to all responses. Existing values of these headers are overwritten.
func NewAppNameVersion(name, version string) (Func, error) {
	if name == "" {
		return nil, errors.New("app name cannot be empty")
	}

	if version == "" {
		return nil, errors.New("app version cannot be empty")
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(appVersionHeader, version)
			w.Header().Set(appNameHeader, name)
			next.ServeHTTP(w, r)
		})
	}, nil
}

// NewAuth creates a Func that implements authentication using an Authenticator.
func NewAuth(auth auth.Authenticator) Func {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authenticated, err := auth.Authenticate(r)
			if err != nil {
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}

			if !authenticated {
				http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// NewLoggingTracing creates a Func that continues a tracing span and finishes it.
func NewLoggingTracing(path string, statusCodeLogger StatusCodeLoggerHandler) (Func, error) {
	if path == "" {
		return nil, errors.New("path cannot be empty")
	}

	return func(next http.Handler) http.Handler {
		otelHandler := otelhttp.NewMiddleware(path)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			corID := getOrSetCorrelationID(r.Header)
			capture := statusCodeLogger.hasCodes() && log.Enabled(slog.LevelError)
			lw := newResponseWriter(w, capture, statusCodeLogger.shouldLog)

			otelHandler.ServeHTTP(lw, r)
			logRequestResponse(corID, lw, r)
			if log.Enabled(slog.LevelError) && statusCodeLogger.shouldLog(lw.status) {
				log.FromContext(r.Context()).Error("failed route execution", slog.String("path", path),
					slog.Int("status", lw.status), slog.String("payload", lw.responsePayload.String()))
			}
		})
	}, nil
}

// NewInjectObservability injects a correlation ID unless one is already present.
func NewInjectObservability() Func {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			corID := getOrSetCorrelationID(r.Header)
			ctx := correlation.ContextWithID(r.Context(), corID)
			ctx = log.WithContext(ctx, slog.With(slog.String(correlation.ID, corID)))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func getOrSetCorrelationID(h http.Header) string {
	cor, ok := h[correlation.HeaderID]
	if !ok {
		corID := correlation.New()
		h.Set(correlation.HeaderID, corID)
		return corID
	}
	if len(cor) == 0 {
		corID := correlation.New()
		h.Set(correlation.HeaderID, corID)
		return corID
	}
	if cor[0] == "" {
		corID := correlation.New()
		h.Set(correlation.HeaderID, corID)
		return corID
	}
	return cor[0]
}

// NewRateLimiting creates a Func that adds a rate limit to a route.
func NewRateLimiting(limiter *rate.Limiter) (Func, error) {
	if limiter == nil {
		return nil, errors.New("limiter cannot be nil")
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !limiter.Allow() {
				slog.Debug("limiting requests...")
				http.Error(w, "Requests greater than limit", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}

// ignore checks if the given url ignored from compression or not.
func ignore(ignoreRoutes []string, url string) bool {
	for _, iURL := range ignoreRoutes {
		if strings.HasPrefix(url, iURL) {
			return true
		}
	}

	return false
}

func parseAcceptEncoding(header string) (string, error) {
	header = strings.TrimSpace(header)
	switch header {
	case "":
		return identityHeader, nil
	case anythingHeader:
		return anythingHeader, nil
	case gzipHeader:
		return gzipHeader, nil
	case deflateHeader:
		return deflateHeader, nil
	case identityHeader:
		return identityHeader, nil
	}

	bestAlg := ""
	bestWeight := -1.0
	identityExcluded := false
	wildcardWeight := -1.0
	var gzipListed, deflateListed bool

	rest := header
	for rest != "" {
		var entry string
		entry, rest, _ = strings.Cut(rest, ",")

		algPart, params, hasParams := strings.Cut(entry, ";")
		algTrimmed := strings.TrimSpace(algPart)
		if algTrimmed == "" {
			continue
		}

		algorithm := normalizeEncoding(algTrimmed)

		weight := 1.0
		if hasParams {
			param, _, _ := strings.Cut(params, ";")
			weight = parseWeight(strings.TrimSpace(param))
		}

		switch algorithm {
		case anythingHeader:
			wildcardWeight = weight
			continue
		case gzipHeader:
			gzipListed = true
		case deflateHeader:
			deflateListed = true
		case identityHeader:
			identityExcluded = weight == 0
		}
		if weight == 0 {
			continue
		}

		if notSupportedCompression(algorithm) {
			continue
		}

		if weight > bestWeight {
			bestWeight = weight
			bestAlg = algorithm
		}
	}

	// A wildcard only covers unlisted codings. Preserve the uncompressed
	// fallback when identity is acceptable.
	if wildcardWeight > 0 && wildcardWeight > bestWeight {
		switch {
		case !identityExcluded:
			return anythingHeader, nil
		case !gzipListed:
			return gzipHeader, nil
		case !deflateListed:
			return deflateHeader, nil
		}
	}
	if bestAlg != "" {
		return bestAlg, nil
	}

	if identityExcluded || wildcardWeight == 0 {
		return "", errors.New("no valid compression encoding accepted by client")
	}

	return identityHeader, nil
}

func normalizeEncoding(s string) string {
	switch {
	case s == gzipHeader || strings.EqualFold(s, gzipHeader):
		return gzipHeader
	case s == deflateHeader || strings.EqualFold(s, deflateHeader):
		return deflateHeader
	case s == identityHeader || strings.EqualFold(s, identityHeader):
		return identityHeader
	case s == anythingHeader:
		return anythingHeader
	default:
		return ""
	}
}

func notSupportedCompression(algorithm string) bool {
	return gzipHeader != algorithm && deflateHeader != algorithm && anythingHeader != algorithm && identityHeader != algorithm
}

// When not present, the default value is 1 according to https://developer.mozilla.org/en-US/docs/Glossary/Quality_values
// q not present or can’t be parsed -> 1.0
// q is < 0 -> 0.0
// q is > 1 -> 1.0.
func parseWeight(qStr string) float64 {
	_, val, ok := strings.Cut(qStr, "=")
	if !ok || strings.Contains(val, "=") {
		return 1.0
	}

	parsedWeight, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
	if err != nil || math.IsNaN(parsedWeight) {
		return 1.0
	}

	return math.Min(1.0, math.Max(0.0, parsedWeight))
}

// NewCompression initializes a compression middleware.
// It supports gzip and zlib-wrapped deflate (RFC 9110 §8.4.1) and preserves pre-encoded responses.
func NewCompression(deflateLevel int, ignoreRoutes ...string) (Func, error) {
	if deflateLevel < -2 || deflateLevel > 9 { // https://www.rfc-editor.org/rfc/rfc1950#page-6
		return nil, fmt.Errorf("invalid compression level %d: want value in range [-2, 9]", deflateLevel)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead || ignore(ignoreRoutes, r.URL.String()) {
				next.ServeHTTP(w, r)
				return
			}

			hdr := r.Header.Get(encoding.AcceptEncodingHeader)
			selectedEncoding, err := parseAcceptEncoding(hdr)
			if err != nil {
				slog.Debug("encoding is not supported in compression middleware, "+
					"and client doesn't accept anything else", slog.String("header", hdr))
				http.Error(w, http.StatusText(http.StatusNotAcceptable), http.StatusNotAcceptable)
				return
			}

			dw := &dynamicCompressionResponseWriter{
				ResponseWriter: w,
				Encoding:       selectedEncoding,
				deflateLevel:   deflateLevel,
			}

			defer func(c io.Closer) {
				err := c.Close()
				if err != nil {
					msgErr := "error in deferred call to Close() method on compression middleware"
					if isErrConnectionReset(err) {
						slog.Info(msgErr, slog.String("header", hdr), log.ErrorAttr(err))
					} else {
						slog.Error(msgErr, slog.String("header", hdr), log.ErrorAttr(err))
					}
				}
			}(dw)

			next.ServeHTTP(dw, r)
		})
	}, nil
}

// isErrConnectionReset detects if an error has happened due to a connection reset, broken pipe or similar.
// Implementation is copied from AWS SDK, package request. We assume that it is a complete genuine implementation.
func isErrConnectionReset(err error) bool {
	errMsg := err.Error()

	// See the explanation here: https://github.com/aws/aws-sdk-go/issues/2525#issuecomment-519263830
	// It is a little vague, but it seems they mean that this specific error happens when we stopped reading for some reason
	// even though there was something to read. This might have happened due to a wrong length header for example.
	// So it might've been our error, not an error of remote server when it closes connection unexpectedly.
	if strings.Contains(errMsg, "read: connection reset") {
		return false
	}

	if strings.Contains(errMsg, "connection reset") ||
		strings.Contains(errMsg, "broken pipe") {
		return true
	}

	return false
}

// bodyAllowedForStatus reports whether a given response status code
// permits a body. See RFC 7230, section 3.3.
// https://github.com/golang/go/blob/6551763a60ce25d171feaa69089a7f1ca60f43b6/src/net/http/transfer.go#L452-L464
func bodyAllowedForStatus(status int) bool {
	switch {
	case status >= 100 && status <= 199:
		return false
	case status == 204:
		return false
	case status == 304:
		return false
	}
	return true
}

// dynamicCompressionResponseWriter lazily initializes gzip/deflate compression on the first Write
// so that http.ErrBodyNotAllowed and empty-body trailer writes are avoided for 204/304/empty responses.
type dynamicCompressionResponseWriter struct {
	http.ResponseWriter
	Encoding      string
	writer        io.Writer
	statusCode    int
	deflateLevel  int
	headerWritten bool
	writeErr      bool
	closed        bool
}

func (w *dynamicCompressionResponseWriter) WriteHeader(statusCode int) {
	if w.statusCode != 0 {
		return
	}
	w.statusCode = statusCode

	if !bodyAllowedForStatus(w.statusCode) {
		// no body allowed so can't compress
		// don't try to write compression header (1f 8b) to body to avoid http.ErrBodyNotAllowed
		w.writer = w.ResponseWriter
		w.headerWritten = true
		w.ResponseWriter.WriteHeader(statusCode)
	}
}

func (w *dynamicCompressionResponseWriter) initWriter() {
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}

	// Do not transform a representation already encoded by the handler.
	if existing := w.Header().Get(encoding.ContentEncodingHeader); existing != "" && !strings.EqualFold(existing, identityHeader) {
		w.writer = w.ResponseWriter
		w.headerWritten = true
		w.ResponseWriter.WriteHeader(w.statusCode)
		return
	}
	switch w.Encoding {
	case gzipHeader:
		gz, err := getGzipWriter(w.ResponseWriter, w.deflateLevel)
		if err != nil {
			w.writer = w.ResponseWriter
		} else {
			w.writer = gz
			w.Header().Set(encoding.ContentEncodingHeader, gzipHeader)
			w.Header().Del(encoding.ContentLengthHeader)
			addVaryHeader(w.Header(), encoding.AcceptEncodingHeader)
		}
	case deflateHeader:
		fl, err := getFlateWriter(w.ResponseWriter, w.deflateLevel)
		if err != nil {
			w.writer = w.ResponseWriter
		} else {
			w.writer = fl
			w.Header().Set(encoding.ContentEncodingHeader, deflateHeader)
			w.Header().Del(encoding.ContentLengthHeader)
			addVaryHeader(w.Header(), encoding.AcceptEncodingHeader)
		}
	case identityHeader, "":
		w.ResponseWriter.Header().Set(encoding.ContentEncodingHeader, identityHeader)
		fallthrough
	// `*`, `identity` and others must fall through here to be served without compression
	default:
		w.writer = w.ResponseWriter
	}

	w.headerWritten = true
	w.ResponseWriter.WriteHeader(w.statusCode)
}

func addVaryHeader(h http.Header, value string) {
	for _, existing := range h.Values(varyHeader) {
		rest := existing
		for rest != "" {
			var part string
			part, rest, _ = strings.Cut(rest, ",")
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}
	h.Add(varyHeader, value)
}

func (w *dynamicCompressionResponseWriter) Write(data []byte) (int, error) {
	if !w.headerWritten {
		w.initWriter()
	}

	n, err := w.writer.Write(data)
	if err != nil {
		w.writeErr = true
	}
	return n, err
}

func (w *dynamicCompressionResponseWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if !w.headerWritten && w.statusCode != 0 {
		w.headerWritten = true
		w.ResponseWriter.WriteHeader(w.statusCode)
	}
	switch cw := w.writer.(type) {
	case *gzip.Writer:
		w.writer = nil
		err := cw.Close()
		if err == nil && !w.writeErr {
			putGzipWriter(cw, w.deflateLevel)
		}
		return err
	case *zlib.Writer:
		w.writer = nil
		err := cw.Close()
		if err == nil && !w.writeErr {
			putFlateWriter(cw, w.deflateLevel)
		}
		return err
	case io.Closer:
		w.writer = nil
		return cw.Close()
	}
	return nil
}

// NewCaching creates a cache layer as a middleware
// when used as part of a middleware chain any middleware later in the chain,
// will not be executed, but the headers it appends will be part of the cache.
func NewCaching(rc *cache.RouteCache) (Func, error) {
	if rc == nil {
		return nil, errors.New("route cache cannot be nil")
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				next.ServeHTTP(w, r)
				return
			}
			err := cache.Handler(w, r, rc, next)
			if err != nil {
				slog.Error("error encountered in the caching middleware", log.ErrorAttr(err))
				return
			}
		})
	}, nil
}

// Chain chains middlewares to a handler func.
func Chain(f http.Handler, mm ...Func) http.Handler {
	for i := len(mm) - 1; i >= 0; i-- {
		f = mm[i](f)
	}
	return f
}

func logRequestResponse(corID string, w *responseWriter, r *http.Request) {
	if !log.Enabled(slog.LevelDebug) {
		return
	}

	remoteAddr := r.RemoteAddr
	if i := strings.LastIndex(remoteAddr, ":"); i != -1 {
		remoteAddr = remoteAddr[:i]
	}

	attrs := []slog.Attr{
		slog.String(correlation.ID, corID),
		slog.String("method", r.Method),
		slog.String("url", r.URL.String()),
		slog.Int("status", w.Status()),
		slog.String("remote-address", remoteAddr),
		slog.String("proto", r.Proto),
	}

	log.FromContext(r.Context()).LogAttrs(r.Context(), slog.LevelDebug, "request log", attrs...)
}
