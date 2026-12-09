// Package flexkube_api is the client for the public FlexKube API, generated
// from openapi.yaml by oapi-codegen (client.gen.go), plus the transport,
// authentication and error handling the generated code leaves to its caller.
//
// openapi.yaml is the public FlexKube API specification.
package flexkube_api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

const (
	// DefaultBaseURL is the provider's default base_url, shared with the other clients.
	DefaultBaseURL = "https://api.i3d.net"

	// defaultRequestTimeout bounds requests whose context carries no deadline,
	// as in one_api. It covers reading the response body as well.
	defaultRequestTimeout = 5 * time.Minute

	// apiKeyHeader carries the provider's api_key. The gateway accepts it as
	// well as the spec's x-api-key; PRIVATE-TOKEN is what one_api and
	// network_api send, and what their log redaction covers.
	apiKeyHeader = "PRIVATE-TOKEN"
)

// apiPath is where the API gateway serves the FlexKube API, relative to
// base_url. The generated paths start with /v1.
var apiPath = []string{"flexkube"}

// ErrNoResponse marks a request that never produced a full HTTP response: a
// dial, TLS, write or read failure, or an expired context. The API may still
// have accepted it, so a create must treat its outcome as unknown. Do also
// returns it for a 2xx body that does not decode.
var ErrNoResponse = errors.New("request did not complete")

// NewAPI builds the generated client for {rawBaseURL}/flexkube. An empty
// rawBaseURL means DefaultBaseURL.
func NewAPI(apiKey string, rawBaseURL string) (*ClientWithResponses, error) {
	if rawBaseURL == "" {
		rawBaseURL = DefaultBaseURL
	}

	baseURL, err := url.Parse(rawBaseURL)
	if err != nil {
		return nil, fmt.Errorf("could not parse base url %s: %w", rawBaseURL, err)
	}

	server := baseURL.JoinPath(apiPath...).String()

	client, err := NewClientWithResponses(server,
		WithHTTPClient(newDoer()),
		WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			req.Header.Set(apiKeyHeader, apiKey)
			return nil
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("could not create flexkube api client: %w", err)
	}

	return client, nil
}

// doer has the transport timeouts of network_api and classifies every failure
// that leaves the caller without a full response as ErrNoResponse.
type doer struct {
	withDeadline    *http.Client
	withoutDeadline *http.Client
}

func newDoer() *doer {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: 3 * time.Minute,
	}

	return &doer{
		withDeadline:    &http.Client{Transport: transport, CheckRedirect: sameOriginRedirect},
		withoutDeadline: &http.Client{Transport: transport, CheckRedirect: sameOriginRedirect, Timeout: defaultRequestTimeout},
	}
}

const maxRedirects = 10

// sameOriginRedirect follows a redirect only to the scheme and host of the
// original request: net/http copies the API key header to the redirect target.
func sameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}

	original := via[0].URL
	if req.URL.Scheme != original.Scheme || req.URL.Host != original.Host {
		return fmt.Errorf("refusing redirect from %s://%s to another origin %s://%s",
			original.Scheme, original.Host, req.URL.Scheme, req.URL.Host)
	}

	return nil
}

func (d *doer) Do(req *http.Request) (*http.Response, error) {
	client := d.withDeadline
	if _, ok := req.Context().Deadline(); !ok {
		client = d.withoutDeadline
	}

	resp, err := client.Do(req)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("failed to do HTTP request: %w", err)
		}

		return nil, fmt.Errorf("failed to do HTTP request: %w: %w", ErrNoResponse, err)
	}

	resp.Body = &classifyingBody{ReadCloser: resp.Body}

	return resp, nil
}

type classifyingBody struct {
	io.ReadCloser
}

func (b *classifyingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("failed to read HTTP response body: %w: %w", ErrNoResponse, err)
	}

	return n, err
}
