// Package json provides helper functions to handle requests and responses.
package json

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/beatlabs/patron/encoding"
	"github.com/beatlabs/patron/encoding/json"
	"github.com/beatlabs/patron/observability/log"
)

// NewRequest creates a request, encodes the body, and sets the appropriate headers.
func NewRequest(ctx context.Context, method string, url string, payload any) (*http.Request, error) {
	buf, err := json.Encode(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewBuffer(buf))
	if err != nil {
		return nil, err
	}

	req.Header.Set(encoding.ContentTypeHeader, json.Type)

	return req, nil
}

// FromResponse checks for valid headers and decodes the payload.
func FromResponse(ctx context.Context, rsp *http.Response, payload any) error {
	if rsp == nil {
		return errors.New("response is nil")
	}

	if rsp.Body != nil {
		defer func() {
			if err := rsp.Body.Close(); err != nil {
				log.FromContext(ctx).Error("failed to close response body", log.ErrorAttr(err))
			}
		}()
	}

	err := validateContentTypeHeader(rsp)
	if err != nil {
		return err
	}

	if rsp.Body == nil {
		return errors.New("response body is nil")
	}

	buf, err := io.ReadAll(rsp.Body)
	if err != nil {
		return err
	}

	return json.DecodeRaw(buf, payload)
}

func validateContentTypeHeader(rsp *http.Response) error {
	header, ok := rsp.Header[encoding.ContentTypeHeader]
	if !ok {
		return errors.New("response content type header key is missing")
	}

	if len(header) == 0 {
		return errors.New("response content type header value is missing")
	}

	mediaType, _, err := mime.ParseMediaType(header[0])
	if err != nil || mediaType != json.Type {
		return fmt.Errorf("invalid content type provided: %s", header[0])
	}

	return nil
}
