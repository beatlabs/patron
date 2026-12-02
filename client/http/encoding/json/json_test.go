// Package json provides helper functions to handle requests and responses.
package json

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type customer struct {
	Name string
}

func TestNewRequest(t *testing.T) {
	t.Parallel()

	got, err := NewRequest(context.Background(), http.MethodPost, "/api/customer", customer{Name: "John Wick"})
	require.NoError(t, err)
	assert.Equal(t, json.Type, got.Header.Get(encoding.ContentTypeHeader))
	assert.Equal(t, int64(20), got.ContentLength)
}

func TestFromResponse(t *testing.T) {
	t.Parallel()

	expected := customer{Name: "John Wick"}
	buf, err := json.Encode(expected)
	require.NoError(t, err)

	type args struct {
		contentType *string
		payload     []byte
	}
	tests := map[string]struct {
		args        args
		expectedErr string
	}{
		"success ":                            {args: args{contentType: stringPointer(json.Type), payload: buf}},
		"success with charset":                {args: args{contentType: stringPointer(json.TypeCharset), payload: buf}},
		"success with uppercase charset":      {args: args{contentType: stringPointer("application/json; charset=UTF-8"), payload: buf}},
		"success with invalid content length": {args: args{contentType: stringPointer(json.Type), payload: buf}},
		"failure, wrong content type":         {args: args{contentType: stringPointer("text/plain"), payload: buf}, expectedErr: "invalid content type provided: text/plain"},
		"failure, empty content type":         {args: args{contentType: stringPointer(""), payload: buf}, expectedErr: "invalid content type provided: "},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rsp := httptest.NewRecorder()
			if tt.args.contentType != nil {
				rsp.Header().Set(encoding.ContentTypeHeader, *tt.args.contentType)
			}

			_, err := rsp.Write(tt.args.payload)
			require.NoError(t, err)

			got := customer{}

			err = FromResponse(context.Background(), rsp.Result(), &got)

			if tt.expectedErr != "" {
				require.EqualError(t, err, tt.expectedErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, expected, got)
			}
		})
	}
}

func TestFromResponseErrors(t *testing.T) {
	t.Parallel()

	t.Run("missing content type header", func(t *testing.T) {
		t.Parallel()

		err := FromResponse(context.Background(), &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, &customer{})
		require.EqualError(t, err, "response content type header key is missing")
	})

	t.Run("empty content type header", func(t *testing.T) {
		t.Parallel()

		err := FromResponse(context.Background(), &http.Response{
			Header: http.Header{encoding.ContentTypeHeader: []string{}},
			Body:   io.NopCloser(strings.NewReader("{}")),
		}, &customer{})
		require.EqualError(t, err, "response content type header value is missing")
	})

	t.Run("nil response", func(t *testing.T) {
		t.Parallel()

		err := FromResponse(context.Background(), nil, &customer{})
		require.EqualError(t, err, "response is nil")
	})

	t.Run("nil response body", func(t *testing.T) {
		t.Parallel()

		err := FromResponse(context.Background(), &http.Response{
			Header: http.Header{encoding.ContentTypeHeader: []string{json.Type}},
		}, &customer{})
		require.EqualError(t, err, "response body is nil")
	})

	t.Run("closes body on invalid content type", func(t *testing.T) {
		t.Parallel()

		body := &trackingReadCloser{Reader: strings.NewReader("internal error")}
		err := FromResponse(context.Background(), &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{encoding.ContentTypeHeader: []string{"text/plain"}},
			Body:       body,
		}, &customer{})
		require.EqualError(t, err, "invalid content type provided: text/plain")
		assert.True(t, body.closed)
	})

	t.Run("read body error", func(t *testing.T) {
		t.Parallel()

		err := FromResponse(context.Background(), &http.Response{
			Header: http.Header{encoding.ContentTypeHeader: []string{json.Type}},
			Body:   failingReadCloser{},
		}, &customer{})
		require.EqualError(t, err, "read failed")
	})
}

func stringPointer(val string) *string {
	return &val
}

type failingReadCloser struct{}

func (failingReadCloser) Read(_ []byte) (int, error) {
	return 0, errors.New("read failed")
}

func (failingReadCloser) Close() error {
	return nil
}

type trackingReadCloser struct {
	io.Reader
	closed bool
}

func (t *trackingReadCloser) Close() error {
	t.closed = true
	return nil
}
