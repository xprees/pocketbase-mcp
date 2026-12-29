package oidc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/luikyv/go-oidc/pkg/goidc"
)

// grantTypes are the ways to get tokens that this server offers.
var grantTypes = []goidc.GrantType{goidc.GrantAuthorizationCode, goidc.GrantRefreshToken}

// clientDocuments fetches client documents and removes the grant types that this
// server does not offer.
//
// An app has one document for all servers, so it lists everything the app can
// do. The library refuses the whole app if one grant type is unknown, and it
// checks that before WithCIMDClientHandler runs.
type clientDocuments struct{ next http.RoundTripper }

// forClientDocuments returns a copy of c, with the same protection.
func forClientDocuments(c *http.Client) *http.Client {
	next := c.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	out := *c
	out.Transport = clientDocuments{next}
	return &out
}

func (t clientDocuments) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.next.RoundTrip(r)
	if err != nil || res.StatusCode != http.StatusOK {
		return res, err
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	_ = res.Body.Close()
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBody {
		return nil, fmt.Errorf("the client document is larger than %d bytes", maxBody)
	}
	raw = withoutOtherGrantTypes(raw)
	res.Body = io.NopCloser(bytes.NewReader(raw))
	res.ContentLength = int64(len(raw))
	res.Header.Set("Content-Length", strconv.Itoa(len(raw)))
	return res, nil
}

// withoutOtherGrantTypes returns the document unchanged if it is not valid, or if
// no grant type would be left, so that the library refuses it.
func withoutOtherGrantTypes(raw []byte) []byte {
	var doc map[string]json.RawMessage
	var listed []goidc.GrantType
	if json.Unmarshal(raw, &doc) != nil || json.Unmarshal(doc["grant_types"], &listed) != nil {
		return raw
	}
	kept := slices.DeleteFunc(slices.Clone(listed), func(g goidc.GrantType) bool { return !slices.Contains(grantTypes, g) })
	if len(kept) == 0 || len(kept) == len(listed) {
		return raw
	}
	var err error
	if doc["grant_types"], err = json.Marshal(kept); err != nil {
		return raw
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}
