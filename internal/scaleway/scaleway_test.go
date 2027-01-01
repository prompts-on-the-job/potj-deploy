package scaleway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/scaleway/scaleway-sdk-go/scw"
	"github.com/stretchr/testify/require"
	"promptsonthejob.nl/deploy/internal/credentials"
	"promptsonthejob.nl/deploy/internal/environment"
	"promptsonthejob.nl/deploy/internal/scaleway"
	"promptsonthejob.nl/deploy/internal/secret"
)

const (
	accessKey = "SCWXXXXXXXXXXXXXXXXX"
	secretKey = "11111111-1111-4111-8111-111111111111"
	project   = "22222222-2222-4222-8222-222222222222"
)

var staging = &environment.Environment{Name: "staging", ProjectID: project}

func TestCheckProject(t *testing.T) {
	for name, test := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"own key":   {200, `{"secrets": [{"name": "eso-credentials"}], "total_count": 1}`, ""},
		"other key": {200, `{"secrets": [], "total_count": 0}`, "is it the key of another environment?"},
		"refused":   {403, `{"type": "permissions_denied", "message": "insufficient permissions"}`, "can't read the project of staging"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/secret-manager/v1beta1/regions/nl-ams/secrets" ||
					r.URL.Query().Get("project_id") != project || r.Header.Get("X-Auth-Token") != secretKey {
					t.Errorf("unexpected request: %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			client, err := scaleway.New(&credentials.Credentials{
				AccessKey: secret.New(accessKey), SecretKey: secret.New(secretKey),
			}, staging, scw.WithAPIURL(server.URL))
			require.NoError(t, err)
			err = client.CheckProject(t.Context())
			if test.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.want)
			require.NotContains(t, err.Error(), secretKey)
		})
	}
}

func TestNewHidesKeys(t *testing.T) {
	_, err := scaleway.New(&credentials.Credentials{
		AccessKey: secret.New("bad-access"), SecretKey: secret.New("bad-secret"),
	}, staging)
	require.EqualError(t, err, "the Scaleway key of staging is not valid")
}
