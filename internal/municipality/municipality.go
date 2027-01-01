// Package municipality reads and extends the lists of municipalities in the
// private repository, and reads the metadata of their identity providers.
package municipality

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Entry is a municipality in the list.
type Entry struct {
	Slug           string   `yaml:"slug"`
	Name           string   `yaml:"name"`
	Active         bool     `yaml:"active"`
	EmailDomains   []string `yaml:"emailDomains"`
	Administrators []string `yaml:"administrators"`
	IDP            IDP      `yaml:"idp"`
}

// IDP is the identity provider of a municipality.
type IDP struct {
	Type            string    `yaml:"type"`
	Issuer          string    `yaml:"issuer"`
	ClientID        string    `yaml:"clientId"`
	ClientSecretRef SecretRef `yaml:"clientSecretRef"`
	ExtraScopes     []string  `yaml:"extraScopes"`
	Config          Endpoints `yaml:"config"`
}

// SecretRef names the client secret: in Secret Manager and in the cluster.
type SecretRef struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

// Endpoints are the addresses Keycloak does not discover by itself.
type Endpoints struct {
	AuthorizationURL string `yaml:"authorizationUrl"`
	TokenURL         string `yaml:"tokenUrl"`
	JWKSURL          string `yaml:"jwksUrl"`
	UserInfoURL      string `yaml:"userInfoUrl"`
	LogoutURL        string `yaml:"logoutUrl"`
}

// DefaultSecretRef is the secret of a municipality unless its entry names
// another one.
func DefaultSecretRef(slug string) SecretRef {
	return SecretRef{Name: "idp-" + slug, Key: "clientSecret"}
}

// The schema is org_<slug>, and a name in PostgreSQL has at most 63 bytes.
var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,58}$`)

// CheckSlug returns an error if slug can't identify a municipality.
func CheckSlug(slug string) error {
	if !slugPattern.MatchString(slug) {
		return fmt.Errorf("%q is not a slug: use at most 59 lower case letters, digits and -", slug)
	}
	return nil
}

// Parse reads a list.
func Parse(data []byte) ([]Entry, error) {
	var list struct {
		Municipalities *[]Entry `yaml:"municipalities"`
	}
	if err := yaml.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	// Left out is not the same as empty: that would close every hub.
	if list.Municipalities == nil {
		return nil, errors.New(`expected "municipalities:" with a list`)
	}
	return *list.Municipalities, nil
}

// Find returns the entry of a municipality, or nil.
func Find(entries []Entry, slug string) *Entry {
	for i := range entries {
		if entries[i].Slug == slug {
			return &entries[i]
		}
	}
	return nil
}

// check returns an error for an entry that would not work, or that would take
// over something of another municipality.
func (e *Entry) check(entries []Entry) error {
	if err := CheckSlug(e.Slug); err != nil {
		return err
	}
	if Find(entries, e.Slug) != nil {
		return fmt.Errorf("%s is already in the list", e.Slug)
	}
	if e.Name == "" || e.IDP.ClientID == "" || len(e.EmailDomains) == 0 {
		return errors.New("a municipality needs a name, a client ID and an e-mail domain")
	}
	for _, domain := range e.EmailDomains {
		if strings.ContainsAny(domain, "@ ") || domain != strings.ToLower(domain) || !strings.Contains(domain, ".") {
			return fmt.Errorf("%q is not an e-mail domain: use lower case, without @", domain)
		}
		for _, other := range entries {
			if slices.ContainsFunc(other.EmailDomains, func(d string) bool { return strings.EqualFold(d, domain) }) {
				return fmt.Errorf("%s is already a domain of %s", domain, other.Slug)
			}
		}
	}
	for _, address := range e.Administrators {
		at := strings.LastIndex(address, "@")
		if at < 1 || !slices.Contains(e.EmailDomains, strings.ToLower(address[at+1:])) {
			return fmt.Errorf("administrator %s has no address in one of the e-mail domains", address)
		}
	}
	return nil
}

var emptyList = regexp.MustCompile(`(?m)^municipalities:[ \t]*\[[ \t]*\][ \t]*$`)

// Append adds an entry to the end of a list. The rest of the file stays as it
// is, comments and layout included.
func Append(data []byte, entry Entry) ([]byte, error) {
	before, err := Parse(data)
	if err != nil {
		return nil, err
	}
	if err := entry.check(before); err != nil {
		return nil, err
	}
	var out []byte
	if len(before) == 0 {
		out = emptyList.ReplaceAll(data, []byte("municipalities:"))
		out = append(bytes.TrimRight(out, "\n"), '\n')
	} else {
		out = append(bytes.TrimRight(bytes.Clone(data), "\n"), "\n\n"...)
	}
	out = append(out, entry.text()...)

	// The text above is put together by hand: check what it means.
	after, err := Parse(out)
	if err != nil || len(after) != len(before)+1 || !sameEntries(after[:len(before)], before) ||
		!sameEntries(after[len(before):], []Entry{entry}) {
		return nil, errors.New("can't add to this list without changing the rest: add the entry by hand")
	}
	return out, nil
}

// sameEntries compares what the entries mean: a list that is left out is the
// same as an empty one.
func sameEntries(a, b []Entry) bool {
	x, errX := yaml.Marshal(a)
	y, errY := yaml.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// text is the entry as in the runbook. The client ID is always quoted: a
// numeric one would be read as a number, and rounded.
func (e *Entry) text() string {
	var b strings.Builder
	line := func(indent int, key, value string) {
		fmt.Fprintf(&b, "%s%s: %s\n", strings.Repeat(" ", indent), key, value)
	}
	b.WriteString("  - slug: " + plain(e.Slug) + "\n")
	line(4, "name", plain(e.Name))
	line(4, "active", fmt.Sprint(e.Active))
	line(4, "emailDomains", flow(e.EmailDomains))
	if len(e.Administrators) > 0 {
		line(4, "administrators", "")
		for _, address := range e.Administrators {
			b.WriteString("      - " + plain(address) + "\n")
		}
	}
	b.WriteString("    idp:\n")
	line(6, "type", plain(e.IDP.Type))
	line(6, "issuer", plain(e.IDP.Issuer))
	line(6, "clientId", quoted(e.IDP.ClientID))
	line(6, "clientSecretRef", fmt.Sprintf("{ name: %s, key: %s }", plain(e.IDP.ClientSecretRef.Name), plain(e.IDP.ClientSecretRef.Key)))
	if len(e.IDP.ExtraScopes) > 0 {
		line(6, "extraScopes", flow(e.IDP.ExtraScopes))
	}
	b.WriteString(e.IDP.Config.Text(6))
	return strings.ReplaceAll(b.String(), ": \n", ":\n")
}

// Text is the config block of an entry. An endpoint that is not known is left
// out.
func (e Endpoints) Text(indent int) string {
	var b strings.Builder
	spaces := strings.Repeat(" ", indent)
	b.WriteString(spaces + "config:\n")
	for _, endpoint := range []struct{ key, url string }{
		{"authorizationUrl", e.AuthorizationURL},
		{"tokenUrl", e.TokenURL},
		{"jwksUrl", e.JWKSURL},
		{"userInfoUrl", e.UserInfoURL},
		{"logoutUrl", e.LogoutURL},
	} {
		if endpoint.url != "" {
			fmt.Fprintf(&b, "%s  %s: %s\n", spaces, endpoint.key, plain(endpoint.url))
		}
	}
	return b.String()
}

var plainPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 ._/@+:-]*$`)

// plain writes a text without quotes if that can't be misread.
func plain(value string) string {
	var read any
	if plainPattern.MatchString(value) && !strings.Contains(value, ": ") && !strings.HasSuffix(value, ":") &&
		yaml.Unmarshal([]byte(value), &read) == nil && read == value {
		return value
	}
	return quoted(value)
}

func quoted(value string) string {
	out, err := yaml.Marshal(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle})
	if err != nil {
		return `""` // Append notices
	}
	return strings.TrimSpace(string(out))
}

func flow(values []string) string {
	words := make([]string, 0, len(values))
	for _, value := range values {
		words = append(words, plain(value))
	}
	return "[" + strings.Join(words, ", ") + "]"
}
