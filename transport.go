//go:build wasip1

package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"

	"github.com/layerai/orc/sdk"
)

// orcTransport sends the Layer SDK's requests through orc_http, which checks
// them against the approved hosts. Requests to Layer's API name the layer
// credential, which orc adds as the Authorization header; signed storage
// URLs carry their own authorization and must not get it.
type orcTransport struct {
	apiHost string
}

func (t orcTransport) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}

	headers := map[string]string{}
	for key, values := range req.Header {
		if len(values) > 0 {
			headers[key] = values[0]
		}
	}

	out := sdk.HTTPRequest{Method: req.Method, URL: req.URL.String(), Headers: headers, Body: body}
	if req.URL.Host == t.apiHost {
		out.Credential = "layer"
	}

	resp, err := sdk.HTTP(out)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", req.Method, req.URL.Redacted(), err)
	}

	header := http.Header{}
	for key, value := range resp.Headers {
		header.Set(key, value)
	}

	return &http.Response{
		Status:        fmt.Sprintf("%d %s", resp.Status, http.StatusText(resp.Status)),
		StatusCode:    resp.Status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(resp.Body)),
		ContentLength: int64(len(resp.Body)),
		Request:       req,
	}, nil
}
