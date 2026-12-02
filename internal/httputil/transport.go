package httputil

import (
	"net/http"
	"net/url"
)

// NewTransport clones the default HTTP transport with the supplied proxy policy.
func NewTransport(proxy func(*http.Request) (*url.URL, error)) *http.Transport {
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		panic("default transport is not a *http.Transport")
	}

	transport := defaultTransport.Clone()
	transport.Proxy = proxy

	return transport
}

// StopRedirect keeps credentials on the endpoint that received the original request.
func StopRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}
