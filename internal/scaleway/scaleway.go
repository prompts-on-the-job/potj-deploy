// Package scaleway uses the Scaleway API with the key of an environment.
package scaleway

import (
	"context"
	"fmt"

	secretmanager "github.com/scaleway/scaleway-sdk-go/api/secret/v1beta1"
	"github.com/scaleway/scaleway-sdk-go/scw"

	"promptsonthejob.nl/deploy/internal/credentials"
	"promptsonthejob.nl/deploy/internal/environment"
)

// Client uses the project of one environment.
type Client struct {
	secrets *secretmanager.API
	env     *environment.Environment
}

// New returns a client. Options are for tests. The configuration file and the
// variables of scw are not read.
func New(c *credentials.Credentials, env *environment.Environment, options ...scw.ClientOption) (*Client, error) {
	options = append([]scw.ClientOption{
		scw.WithAuth(c.AccessKey.Expose(), c.SecretKey.Expose()),
		scw.WithDefaultRegion(scw.RegionNlAms),
		scw.WithDefaultProjectID(env.ProjectID),
	}, options...)
	client, err := scw.NewClient(options...)
	if err != nil {
		// The error of the SDK quotes a malformed key.
		return nil, fmt.Errorf("the Scaleway key of %s is not valid", env.Name)
	}
	return &Client{secrets: secretmanager.NewAPI(client), env: env}, nil
}

// bootstrapSecret is put in every project by infra/bootstrap.
const bootstrapSecret = "eso-credentials"

// CheckProject returns an error if the key can't read the project of the
// environment, for example because it is the key of the other one.
func (c *Client) CheckProject(ctx context.Context) error {
	name := bootstrapSecret
	found, err := c.secrets.ListSecrets(&secretmanager.ListSecretsRequest{
		ProjectID: &c.env.ProjectID,
		Name:      &name,
	}, scw.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("the Scaleway key can't read the project of %s: %w", c.env.Name, err)
	}
	if len(found.Secrets) == 0 {
		return fmt.Errorf("the Scaleway key doesn't see %s in the project of %s: is it the key of another environment?", name, c.env.Name)
	}
	return nil
}
