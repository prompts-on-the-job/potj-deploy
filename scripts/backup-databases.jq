# The databases to back up before applying a plan (`tofu show -json`): those
# whose schema an existing release or operator may migrate, one per line.
# A first install only creates, so it needs none. Used by deploy-stage.sh.
[
  .resource_changes[]?
  | select(.change.actions | index("update") or index("delete"))
  | if .address == "module.apps.helm_release.app" then "potj"
    elif .address == "module.apps.helm_release.idm" then "keycloak"
    # Another operator version brings another Keycloak version.
    elif .address | startswith("module.addons.kustomization_resource.keycloak_operator[") then "keycloak"
    else empty end
] | unique[]
