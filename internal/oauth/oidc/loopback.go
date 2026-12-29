package oidc

import (
	"context"
	"net/url"
	"slices"
)

type redirectKey struct{}

// loopbackBase returns the redirect address of this request and the same
// address without its port, if it is http://localhost:PORT.
//
// Desktop apps listen on a random port, so their document lists the address
// without one (RFC 8252). The library handles 127.0.0.1 but not localhost.
func loopbackBase(ctx context.Context) (requested, base string, ok bool) {
	requested, _ = ctx.Value(redirectKey{}).(string)
	u, err := url.Parse(requested)
	if err != nil || u.Scheme != "http" || u.Hostname() != "localhost" || u.Port() == "" || u.User != nil {
		return "", "", false
	}
	u.Host = "localhost"
	return requested, u.String(), true
}

func withLoopbackPort(ctx context.Context, uris []string) []string {
	requested, base, ok := loopbackBase(ctx)
	if !ok || !slices.Contains(uris, base) || slices.Contains(uris, requested) {
		return uris
	}
	return append(slices.Clone(uris), requested)
}

// withoutLoopbackPort undoes withLoopbackPort before a client is cached.
func withoutLoopbackPort(ctx context.Context, uris []string) []string {
	requested, base, ok := loopbackBase(ctx)
	if !ok || !slices.Contains(uris, base) {
		return uris
	}
	return slices.DeleteFunc(slices.Clone(uris), func(u string) bool { return u == requested })
}
