package municipality

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Discover reads the endpoints of an identity provider from its discovery
// document.
func Discover(ctx context.Context, client *http.Client, issuer string) (Endpoints, error) {
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return Endpoints{}, fmt.Errorf("the issuer must be an https address, not %q", issuer)
	}
	address := strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return Endpoints{}, err
	}
	response, err := client.Do(request)
	if err != nil {
		return Endpoints{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return Endpoints{}, fmt.Errorf("%s: %s", address, response.Status)
	}
	var document struct {
		Issuer        string `json:"issuer"`
		Authorization string `json:"authorization_endpoint"`
		Token         string `json:"token_endpoint"`
		JWKS          string `json:"jwks_uri"`
		UserInfo      string `json:"userinfo_endpoint"`
		EndSession    string `json:"end_session_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&document); err != nil {
		return Endpoints{}, fmt.Errorf("%s is not a discovery document: %w", address, err)
	}
	// Keycloak compares the issuer with the one in the tokens, exactly.
	if document.Issuer != issuer {
		return Endpoints{}, fmt.Errorf("the identity provider calls itself %q, not %q: ask its administrator which issuer is right", document.Issuer, issuer)
	}
	endpoints := Endpoints{
		AuthorizationURL: document.Authorization,
		TokenURL:         document.Token,
		JWKSURL:          document.JWKS,
		UserInfoURL:      document.UserInfo,
		LogoutURL:        document.EndSession,
	}
	if endpoints.AuthorizationURL == "" || endpoints.TokenURL == "" || endpoints.JWKSURL == "" {
		return Endpoints{}, fmt.Errorf("%s lacks the authorization, token or key endpoint", address)
	}
	return endpoints, nil
}
