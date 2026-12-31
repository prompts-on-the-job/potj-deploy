terraform {
  required_providers {
    helm    = { source = "hashicorp/helm", version = "~> 3.3" }
    kubectl = { source = "alekc/kubectl", version = "~> 3.0" }
    local   = { source = "hashicorp/local", version = "~> 2.5" }
  }
}

data "terraform_remote_state" "platform" {
  backend = "s3"
  config = {
    bucket                      = "potj-production-tfstate"
    key                         = "platform.tfstate"
    region                      = "nl-ams"
    endpoints                   = { s3 = "https://s3.nl-ams.scw.cloud" }
    use_path_style              = true
    skip_credentials_validation = true
    skip_region_validation      = true
    skip_requesting_account_id  = true
    skip_s3_checksum            = true
  }
}

locals {
  platform = data.terraform_remote_state.platform.outputs
  kube     = local.platform.kubeconfig
  # The same file for staging and production.
  versions = yamldecode(file("${path.module}/../../../versions.yaml"))
}

provider "helm" {
  kubernetes = {
    host                   = local.kube.host
    token                  = local.kube.token
    cluster_ca_certificate = base64decode(local.kube.cluster_ca_certificate)
  }
}

provider "kubectl" {
  host                   = local.kube.host
  token                  = local.kube.token
  cluster_ca_certificate = base64decode(local.kube.cluster_ca_certificate)
  load_config_file       = false
}

module "apps" {
  source               = "../../../stacks/apps"
  env                  = "production"
  project_id           = local.platform.project_id
  domain               = local.platform.domain
  kikos_image_tag      = local.versions.kikos_image_tag
  mcp_image_tag        = local.versions.mcp_image_tag
  postgres             = local.platform.postgres
  private_network_cidr = local.platform.private_network_cidr
  smtp_host            = local.platform.smtp_host
  kubeconfig_file      = local.platform.kubeconfig_file
}
