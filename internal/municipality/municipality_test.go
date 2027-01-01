package municipality_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/municipality"
)

const list = `# Comment at the top.
municipalities:
  - slug: leiden
    name: Gemeente Leiden
    active: true   # a comment
    emailDomains: [leiden.nl]
    idp:
      type: oidc
      clientId: "123456789012345678901"
      somethingNew: kept
`

func entry() municipality.Entry {
	return municipality.Entry{
		Slug: "den-haag", Name: "Gemeente Den Haag", Active: true,
		EmailDomains:   []string{"denhaag.nl"},
		Administrators: []string{"beheer@denhaag.nl"},
		IDP: municipality.IDP{
			Type: "oidc", Issuer: "https://login.example/tenant/v2.0", ClientID: "403181660801073655",
			ClientSecretRef: municipality.DefaultSecretRef("den-haag"),
			ExtraScopes:     []string{"urn:zitadel:iam:org:id:1"},
			Config: municipality.Endpoints{
				AuthorizationURL: "https://login.example/authorize",
				TokenURL:         "https://login.example/token",
				JWKSURL:          "https://login.example/keys",
			},
		},
	}
}

const added = `  - slug: den-haag
    name: Gemeente Den Haag
    active: true
    emailDomains: [denhaag.nl]
    administrators:
      - beheer@denhaag.nl
    idp:
      type: oidc
      issuer: https://login.example/tenant/v2.0
      clientId: "403181660801073655"
      clientSecretRef: { name: idp-den-haag, key: clientSecret }
      extraScopes: [urn:zitadel:iam:org:id:1]
      config:
        authorizationUrl: https://login.example/authorize
        tokenUrl: https://login.example/token
        jwksUrl: https://login.example/keys
`

func TestAppend(t *testing.T) {
	out, err := municipality.Append([]byte(list), entry())
	require.NoError(t, err)
	require.Equal(t, list+"\n"+added, string(out))
}

func TestAppendToEmptyList(t *testing.T) {
	out, err := municipality.Append([]byte("# Comment.\nmunicipalities: []\n"), entry())
	require.NoError(t, err)
	require.Equal(t, "# Comment.\nmunicipalities:\n"+added, string(out))
}

func TestAppendWithoutOptional(t *testing.T) {
	for _, none := range [][]string{nil, {}} {
		e := entry()
		e.Administrators, e.IDP.ExtraScopes = none, none
		out, err := municipality.Append([]byte(list), e)
		require.NoError(t, err)
		require.NotContains(t, string(out), "administrators")
		require.NotContains(t, string(out), "extraScopes")
	}
}

func TestAppendQuotes(t *testing.T) {
	// Texts YAML would read as something else, or not at all.
	for _, name := range []string{"true", "no", "null", "1e3", "Súdwest-Fryslân", `a "b": c # d`, "'s-Hertogenbosch", "x: y", "- a", "a:"} {
		e := entry()
		e.Name = name
		out, err := municipality.Append([]byte(list), e)
		require.NoError(t, err, name)
		entries, err := municipality.Parse(out)
		require.NoError(t, err)
		require.Equal(t, name, municipality.Find(entries, "den-haag").Name)
	}
}

func TestAppendRefuses(t *testing.T) {
	for want, change := range map[string]func(*municipality.Entry){
		`"Den_Haag" is not a slug`:                   func(e *municipality.Entry) { e.Slug = "Den_Haag" },
		"leiden is already in the list":              func(e *municipality.Entry) { e.Slug = "leiden" },
		"leiden.nl is already a domain of leiden":    func(e *municipality.Entry) { e.EmailDomains = []string{"leiden.nl"} },
		`"@denhaag.nl" is not an e-mail domain`:      func(e *municipality.Entry) { e.EmailDomains = []string{"@denhaag.nl"} },
		"administrator a@other.nl has no address in": func(e *municipality.Entry) { e.Administrators = []string{"a@other.nl"} },
		"needs a name, a client ID and an e-mail":    func(e *municipality.Entry) { e.IDP.ClientID = "" },
	} {
		e := entry()
		change(&e)
		_, err := municipality.Append([]byte(list), e)
		require.ErrorContains(t, err, want)
	}
	// Another key after the list: the entry would end up in there.
	_, err := municipality.Append([]byte(list+"other:\n  - a\n"), entry())
	require.ErrorContains(t, err, "add the entry by hand")
	_, err = municipality.Append([]byte("municipality: []\n"), entry())
	require.ErrorContains(t, err, `expected "municipalities:" with a list`)
}

func TestCheckSlug(t *testing.T) {
	require.NoError(t, municipality.CheckSlug(strings.Repeat("a", 59)))
	for _, slug := range []string{"", "-a", "a b", "a;b", "../a", strings.Repeat("a", 60)} {
		require.Error(t, municipality.CheckSlug(slug), slug)
	}
}

func TestDiscover(t *testing.T) {
	document := `{"issuer": "%s", "authorization_endpoint": "https://a", "token_endpoint": "https://t", "jwks_uri": "https://k", "userinfo_endpoint": "https://u", "end_session_endpoint": "https://e"}`
	var body string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tenant/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, body)
	}))
	defer server.Close()
	issuer := server.URL + "/tenant"

	body = fmt.Sprintf(document, issuer)
	endpoints, err := municipality.Discover(t.Context(), server.Client(), issuer)
	require.NoError(t, err)
	require.Equal(t, "config:\n  authorizationUrl: https://a\n  tokenUrl: https://t\n  jwksUrl: https://k\n  userInfoUrl: https://u\n  logoutUrl: https://e\n", endpoints.Text(0))

	body = fmt.Sprintf(document, issuer+"/")
	_, err = municipality.Discover(t.Context(), server.Client(), issuer)
	require.ErrorContains(t, err, "calls itself")
	body = `{"issuer": "` + issuer + `"}`
	_, err = municipality.Discover(t.Context(), server.Client(), issuer)
	require.ErrorContains(t, err, "lacks the authorization")
	_, err = municipality.Discover(t.Context(), server.Client(), server.URL+"/other")
	require.ErrorContains(t, err, "404")
	_, err = municipality.Discover(t.Context(), server.Client(), "http://login.example")
	require.ErrorContains(t, err, "must be an https address")
}
