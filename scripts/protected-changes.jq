# The resources in a plan (`tofu show -json`) that are deleted or replaced
# while they hold data or identity, one per line. Used by deploy-stage.sh.
def protected:
  (.type | IN(
    "scaleway_rdb_instance", "scaleway_rdb_database",
    "scaleway_k8s_cluster", "scaleway_vpc_private_network",
    "scaleway_secret", "random_password",
    "scaleway_lb_ip", "scaleway_tem_domain",
    "kubernetes_namespace_v1", "helm_release"
  ))
  # The claim of the uploads volume.
  or (.type == "kubectl_manifest" and (.address | endswith(".media")))
  # Deleting a CRD deletes every resource of its kind.
  or (.type == "kustomization_resource" and (.index | tostring | contains("CustomResourceDefinition")));

.resource_changes[]?
| select((.change.actions | index("delete")) and protected)
| "  \(.address) (\(.change.actions | join(", ")))"
