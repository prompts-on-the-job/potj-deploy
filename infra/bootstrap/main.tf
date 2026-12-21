# Bootstrap (docs/scaleway.md §2): what CI cannot create for itself.
#
# Per environment: a Scaleway project, a bucket for the OpenTofu state, and
# IAM applications with API keys for CI, External Secrets and SMTP (TEM).
# The keys for ESO and SMTP go straight into the project's Secret Manager;
# the CI key is an output to copy into the GitHub environment.
#
# Applied by a human with organisation-level credentials:
#   export SCW_CONFIG_PATH=$HOME/.config/scw/none.yaml   # no CLI profile (docs/runbooks/setup.md step 3)
#   export SCW_ACCESS_KEY=... SCW_SECRET_KEY=... SCW_DEFAULT_ORGANIZATION_ID=...
#   export TF_VAR_state_passphrase=...      # see README
#   tofu init && tofu apply
# Once the state is in the production bucket (docs/runbooks/setup.md step 5), the backend
# needs the production CI key in AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY:
# Object Storage only sees buckets of the API key's preferred project.

terraform {
  required_version = ">= 1.11"
  required_providers {
    scaleway = { source = "scaleway/scaleway", version = "~> 2.94" }
  }

  # Local state, encrypted. After the first apply, move it into the
  # production state bucket (README "Bootstrap").
  encryption {
    key_provider "pbkdf2" "main" {
      passphrase = var.state_passphrase
    }
    method "aes_gcm" "main" {
      keys = key_provider.pbkdf2.main
    }
    state {
      method   = method.aes_gcm.main
      enforced = true
    }
    plan {
      method   = method.aes_gcm.main
      enforced = true
    }
  }

  backend "s3" {
    bucket                      = "potj-production-tfstate"
    key                         = "bootstrap.tfstate"
    region                      = "nl-ams"
    endpoints                   = { s3 = "https://s3.nl-ams.scw.cloud" }
    use_path_style              = true
    use_lockfile                = true
    skip_credentials_validation = true
    skip_region_validation      = true
    skip_requesting_account_id  = true
    skip_s3_checksum            = true
  }
}

provider "scaleway" {
  region = "nl-ams"
  zone   = "nl-ams-1"
}

locals {
  environments = toset(var.environments)

  # IAM applications per environment and the permission sets they get on
  # that environment's project. Permission set names: verify against
  # `scw iam permission-set list` before the first apply.
  applications = {
    ci   = ["AllProductsFullAccess"]
    eso  = ["SecretManagerReadOnly", "SecretManagerSecretAccess"]
    smtp = ["TransactionalEmailEmailApiCreate"]
  }
  app_env = {
    for pair in setproduct(var.environments, keys(local.applications)) :
    "${pair[0]}-${pair[1]}" => { env = pair[0], app = pair[1] }
  }
}

resource "scaleway_account_project" "env" {
  for_each    = local.environments
  name        = "potj-${each.key}"
  description = "Prompts on the Job, ${each.key}"
}

resource "scaleway_object_bucket" "state" {
  for_each   = local.environments
  name       = "potj-${each.key}-tfstate"
  project_id = scaleway_account_project.env[each.key].id
  versioning {
    enabled = true
  }
  lifecycle_rule {
    id      = "old-state-versions"
    enabled = true
    noncurrent_version_expiration {
      noncurrent_days = 90
    }
  }
}

resource "scaleway_iam_application" "app" {
  for_each    = local.app_env
  name        = "potj-${each.value.env}-${each.value.app}"
  description = "Prompts on the Job ${each.value.env}: ${each.value.app}"
}

resource "scaleway_iam_policy" "app" {
  for_each       = local.app_env
  name           = "potj-${each.value.env}-${each.value.app}"
  application_id = scaleway_iam_application.app[each.key].id
  rule {
    project_ids          = [scaleway_account_project.env[each.value.env].id]
    permission_set_names = local.applications[each.value.app]
  }
}

resource "scaleway_iam_api_key" "app" {
  for_each           = local.app_env
  application_id     = scaleway_iam_application.app[each.key].id
  default_project_id = scaleway_account_project.env[each.value.env].id
  description        = "potj-${each.value.env}-${each.value.app}"

  lifecycle {
    # Scaleway gives new keys a default expiry (one year). Rotate before it
    # with `tofu apply -replace=...`; don't let the default force a
    # replacement on every apply.
    ignore_changes = [expires_at]
  }
}

# Credentials the cluster needs, as JSON in Secret Manager. ESO reads
# smtp-credentials; the addons stage reads eso-credentials to authenticate
# ESO itself.
locals {
  stored = {
    for pair in setproduct(var.environments, ["eso", "smtp"]) :
    "${pair[0]}-${pair[1]}" => { env = pair[0], app = pair[1] }
  }
  stored_names = {
    eso  = "eso-credentials"
    smtp = "smtp-credentials"
  }
}

resource "scaleway_secret" "credentials" {
  for_each    = local.stored
  name        = local.stored_names[each.value.app]
  path        = "/potj"
  project_id  = scaleway_account_project.env[each.value.env].id
  description = "API key of IAM application potj-${each.key} (bootstrap)"
}

resource "scaleway_secret_version" "credentials" {
  for_each  = local.stored
  secret_id = scaleway_secret.credentials[each.key].id
  data = jsonencode(
    each.value.app == "smtp" ? {
      # TEM SMTP: user = project ID, password = an API secret key.
      username = scaleway_account_project.env[each.value.env].id
      password = scaleway_iam_api_key.app[each.key].secret_key
      } : {
      access_key = scaleway_iam_api_key.app[each.key].access_key
      secret_key = scaleway_iam_api_key.app[each.key].secret_key
    }
  )
}
