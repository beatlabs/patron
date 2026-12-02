// Package http provides a client with included tracing capabilities.
package http

import (
	"compress/flate"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/beatlabs/patron/correlation"
	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/reliability/circuitbreaker"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// Client interface of an HTTP client.
type Client interface {
	Do(req *http.Request) (*http.Response, error)
}

// TracedClient defines an HTTP client with tracing integrated.
type TracedClient struct {
	cl *http.Client
	cb *circuitbreaker.CircuitBreaker
}

// New creates a new HTTP client.
func New(oo ...OptionFunc) (*TracedClient, error) {
	tc := &TracedClient{
		cl: &http.Client{
			Timeout:   60 * time.Second,
			Transport: otelhttp.NewTransport(http.DefaultTransport),
		},
		cb: nil,
	}

	for _, o := range oo {
		err := o(tc)
		if err != nil {
			return nil, err
		}
	}

	return tc, nil
}

// Do execute an HTTP request with integrated tracing and tracing propagation downstream.
func (tc *TracedClient) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set(correlation.HeaderID, correlation.IDFromContext(req.Context()))

	rsp, err := tc.do(req)
	if err != nil {
		return rsp, err
	}

	if hdr := rsp.Header.Get(encoding.ContentEncodingHeader); hdr != "" {
		var decompressed bool
		rsp.Body, decompressed, err = decompress(hdr, rsp.Body)
		if err != nil {
			return nil, err
		}
		if decompressed {
			rsp.Header.Del(encoding.ContentEncodingHeader)
			rsp.Header.Del(encoding.ContentLengthHeader)
			rsp.ContentLength = -1
			rsp.Uncompressed = true
		}
	}

	return rsp, nil
}

func (tc *TracedClient) do(req *http.Request) (*http.Response, error) {
	if tc.cb == nil {
		return tc.cl.Do(req)
	}

	var capturedRsp *http.Response
	r, err := tc.cb.Execute(req.Context(), func() (any, error) {
		rsp, doErr := tc.cl.Do(req) // nolint:bodyclose
		if doErr != nil && rsp != nil {
			if rsp.Body != nil {
				_ = rsp.Body.Close()
			}
			capturedRsp = rsp
		}
		return rsp, doErr
	})
	if err != nil {
		return capturedRsp, err
	}

	rsp, ok := r.(*http.Response)
	if !ok {
		return nil, errors.New("failed to type assert to response")
	}

	return rsp, nil
}

const (
	encodingGzip    = "gzip"
	encodingDeflate = "deflate"
)

// joinedReadCloser closes both the decompressor and the underlying body so the
// TCP connection is returned to the pool when the caller closes the response body.
type joinedReadCloser struct {
	io.Reader
	decompressor io.Closer
	body         io.Closer
}

func (j *joinedReadCloser) Close() error {
	return errors.Join(j.decompressor.Close(), j.body.Close())
}

func decompress(hdr string, body io.ReadCloser) (io.ReadCloser, bool, error) {
	switch hdr {
	case encodingGzip:
		gr, err := gzip.NewReader(body)
		if err != nil {
			_ = body.Close()
			return nil, false, err
		}
		return &joinedReadCloser{Reader: gr, decompressor: gr, body: body}, true, nil
	case encodingDeflate:
		fr := flate.NewReader(body)
		return &joinedReadCloser{Reader: fr, decompressor: fr, body: body}, true, nil
	default:
		return body, false, nil
	}
}
