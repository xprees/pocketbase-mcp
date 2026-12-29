package custom

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var (
	placeholder    = regexp.MustCompile(`\{([^{}]*)\}`)
	parameterName  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)
	addressPattern = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://[^\s?#]+$`)
)

// address is the URI of a resource, with parameters such as pb://stats/{period}.
type address struct {
	pattern *regexp.Regexp
	names   []string
	input   map[string]any
}

// placeholders returns the names in text. Each has to be a required property of
// the input.
func placeholders(text string, input map[string]any) ([]string, error) {
	var names []string
	for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if !parameterName.MatchString(name) || slices.Contains(names, name) {
			return nil, fmt.Errorf("{%s} is not a valid parameter, or is used twice", name)
		}
		if _, ok := properties(input)[name]; !ok || !isRequired(input, name) {
			return nil, fmt.Errorf("{%s} is not described as a required parameter", name)
		}
		names = append(names, name)
	}
	if strings.ContainsAny(placeholder.ReplaceAllString(text, ""), "{}") {
		return nil, errors.New("it has a { or } without its partner")
	}
	return names, nil
}

func parseAddress(uri string, input map[string]any) (*address, error) {
	fail := func(err error) (*address, error) { return nil, fmt.Errorf("uri %q: %w", uri, err) }
	if !addressPattern.MatchString(uri) {
		return fail(errors.New("it must look like pb://stats/posts, without ? or #"))
	}
	names, err := placeholders(uri, input)
	if err != nil {
		return fail(err)
	}
	for name := range properties(input) {
		if !slices.Contains(names, name) {
			return fail(fmt.Errorf("the parameter %q is not in it", name))
		}
	}
	pattern, last := "^", 0
	for _, at := range placeholder.FindAllStringIndex(uri, -1) {
		pattern += regexp.QuoteMeta(uri[last:at[0]]) + "([^/?#]+)"
		last = at[1]
	}
	re, err := regexp.Compile(pattern + regexp.QuoteMeta(uri[last:]) + "$")
	if err != nil {
		return fail(err)
	}
	return &address{pattern: re, names: names, input: input}, nil
}

// params reads the parameters from an address that a client asks for. The
// caller still has to validate them.
func (a *address) params(uri string) (map[string]any, bool) {
	m := a.pattern.FindStringSubmatch(uri)
	if m == nil {
		return nil, false
	}
	out := map[string]any{}
	for i, name := range a.names {
		text, err := url.PathUnescape(m[i+1])
		if err != nil {
			return nil, false
		}
		out[name] = text
		// An address holds only text, so turn it into the described type.
		prop, _ := properties(a.input)[name].(map[string]any)
		switch prop["type"] {
		case "integer", "number", "boolean":
			var value any
			if json.Unmarshal([]byte(text), &value) == nil && value != nil {
				out[name] = value
			}
		}
	}
	return out, true
}
