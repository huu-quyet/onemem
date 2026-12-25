package modelclient

import (
	"errors"
	"net/http"
)

// setHeaders puts the caller headers and the key on a request. With no
// authHeader the key is a bearer token; otherwise it is sent as it is.
func setHeaders(req *http.Request, apiKey, authHeader string, extra map[string]string) {
	for name, value := range extra {
		req.Header.Set(name, value)
	}
	req.Header.Set("Content-Type", "application/json")
	switch {
	case apiKey == "":
	case authHeader == "":
		req.Header.Set("Authorization", "Bearer "+apiKey)
	default:
		req.Header.Set(authHeader, apiKey)
	}
}

// refuseOtherHost keeps the key and the memory content on the configured host:
// net/http drops Authorization on a redirect to another host, but not a custom
// key header, and a 307 repeats the body.
func refuseOtherHost(req *http.Request, via []*http.Request) error {
	if first := via[0].URL; req.URL.Host != first.Host || req.URL.Scheme != first.Scheme {
		return errors.New("model endpoint redirected to another host")
	}
	if len(via) >= 5 {
		return errors.New("model endpoint redirected too often")
	}
	return nil
}
