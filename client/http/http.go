// Package http provides a client with included tracing capabilities.
package http

import (
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"net/http"
	"sync"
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

	// These responses can describe an encoded representation without carrying it.
	if req.Method == http.MethodHead || rsp.StatusCode < 200 || rsp.StatusCode == http.StatusNoContent || rsp.StatusCode == http.StatusNotModified {
		return rsp, nil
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

var gzipReaderPool sync.Pool

type emptyFlateReader struct{}

func (emptyFlateReader) Read([]byte) (int, error) { return 0, io.EOF }
func (emptyFlateReader) ReadByte() (byte, error)  { return 0, io.EOF }

// joinedReadCloser closes both the decompressor and the underlying body so the
// TCP connection is returned to the pool when the caller closes the response body.
type joinedReadCloser struct {
	reader       io.Reader
	decompressor io.Closer
	body         io.Closer
	pooledGzip   *gzip.Reader
	closed       bool
}

func (j *joinedReadCloser) Read(p []byte) (int, error) {
	if j.closed || j.reader == nil {
		return 0, io.ErrClosedPipe
	}
	return j.reader.Read(p)
}

func (j *joinedReadCloser) Close() error {
	if j.closed {
		return nil
	}
	j.closed = true

	var err error
	if j.decompressor != nil {
		err = j.decompressor.Close()
	}
	var bodyErr error
	if j.body != nil {
		bodyErr = j.body.Close()
	}
	closeErr := errors.Join(err, bodyErr)

	gr := j.pooledGzip
	j.reader = nil
	j.decompressor = nil
	j.body = nil
	j.pooledGzip = nil

	if gr != nil && closeErr == nil {
		// Detach the underlying response body reader before pooling without allocating a bufio.Reader.
		_ = gr.Reset(emptyFlateReader{})
		gzipReaderPool.Put(gr)
	}

	return closeErr
}

func decompress(hdr string, body io.ReadCloser) (io.ReadCloser, bool, error) {
	switch hdr {
	case encodingGzip:
		var gr *gzip.Reader
		var err error
		if pooled, ok := gzipReaderPool.Get().(*gzip.Reader); ok && pooled != nil {
			gr = pooled
			err = gr.Reset(body)
		} else {
			gr, err = gzip.NewReader(body)
		}
		if err != nil {
			_ = body.Close()
			return nil, false, err
		}
		return &joinedReadCloser{reader: gr, decompressor: gr, body: body, pooledGzip: gr}, true, nil
	case encodingDeflate:
		fr, err := zlib.NewReader(body)
		if err != nil {
			return nil, false, errors.Join(err, body.Close())
		}
		return &joinedReadCloser{reader: fr, decompressor: fr, body: body}, true, nil
	default:
		return body, false, nil
	}
}
