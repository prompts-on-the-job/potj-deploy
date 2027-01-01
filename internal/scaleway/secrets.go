package scaleway

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	secretmanager "github.com/scaleway/scaleway-sdk-go/api/secret/v1beta1"
	"github.com/scaleway/scaleway-sdk-go/scw"

	"promptsonthejob.nl/deploy/internal/secret"
)

// Secret is a secret in Secret Manager, without its value.
type Secret struct {
	ID   string
	Name string
}

// Version is one value a secret has or had. The latest enabled one is used.
type Version struct {
	Revision uint32
	Status   string
	Created  time.Time
}

// Enabled reports whether the version can be used.
func (v Version) Enabled() bool {
	return v.Status == string(secretmanager.SecretVersionStatusEnabled)
}

// Secret finds a secret of the environment.
func (c *Client) Secret(ctx context.Context, name string) (*Secret, error) {
	found, err := c.secrets.ListSecrets(&secretmanager.ListSecretsRequest{
		ProjectID: &c.env.ProjectID,
		Name:      &name,
	}, scw.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	for _, s := range found.Secrets {
		if s.Name == name {
			return &Secret{ID: s.ID, Name: s.Name}, nil
		}
	}
	return nil, fmt.Errorf("there is no secret %s in Secret Manager: the platform stage makes it, in the first deploy with this municipality in the list", name)
}

// Versions lists the versions of a secret, newest first.
func (c *Client) Versions(ctx context.Context, s *Secret) ([]Version, error) {
	found, err := c.secrets.ListSecretVersions(&secretmanager.ListSecretVersionsRequest{SecretID: s.ID},
		scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	versions := make([]Version, 0, len(found.Versions))
	for _, v := range found.Versions {
		version := Version{Revision: v.Revision, Status: string(v.Status)}
		if v.CreatedAt != nil {
			version.Created = *v.CreatedAt
		}
		versions = append(versions, version)
	}
	slices.SortFunc(versions, func(a, b Version) int { return int(b.Revision) - int(a.Revision) })
	return versions, nil
}

// AddVersion gives a secret a new value. Older versions stay enabled.
func (c *Client) AddVersion(ctx context.Context, s *Secret, value secret.String) (uint32, error) {
	version, err := c.secrets.CreateSecretVersion(&secretmanager.CreateSecretVersionRequest{
		SecretID: s.ID,
		Data:     []byte(value.Expose()),
	}, scw.WithContext(ctx))
	if err != nil {
		return 0, err
	}
	return version.Revision, nil
}

// Disable disables a version, so that an older one may become the latest.
func (c *Client) Disable(ctx context.Context, s *Secret, revision uint32) error {
	_, err := c.secrets.DisableSecretVersion(&secretmanager.DisableSecretVersionRequest{
		SecretID: s.ID,
		Revision: strconv.FormatUint(uint64(revision), 10),
	}, scw.WithContext(ctx))
	return err
}

// IsCurrent reports whether value is that of the latest enabled version.
func (c *Client) IsCurrent(ctx context.Context, s *Secret, value []byte) (bool, error) {
	version, err := c.secrets.AccessSecretVersion(&secretmanager.AccessSecretVersionRequest{
		SecretID: s.ID,
		Revision: "latest_enabled",
	}, scw.WithContext(ctx))
	if err != nil {
		return false, err
	}
	return bytes.Equal(version.Data, value), nil
}
